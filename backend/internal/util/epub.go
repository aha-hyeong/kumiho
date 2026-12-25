package util

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// ContainerXml META-INF/container.xml structure
type ContainerXml struct {
	XMLName   xml.Name `xml:"container"`
	Rootfiles struct {
		Rootfile []struct {
			FullPath string `xml:"full-path,attr"`
		} `xml:"rootfile"`
	} `xml:"rootfiles"`
}

// OpfXml .opf file structure (simplified)
type OpfXml struct {
	XMLName  xml.Name `xml:"package"`
	Metadata struct {
		Title       []string `xml:"title"`
		Creator     []string `xml:"creator"`
		Description []string `xml:"description"`
		Publisher   []string `xml:"publisher"`
		Date        []string `xml:"date"`
		Subject     []string `xml:"subject"`
		Identifier  []struct {
			ID     string `xml:"id,attr"`
			Scheme string `xml:"scheme,attr"`
			Value  string `xml:",chardata"`
		} `xml:"identifier"`
		Meta []struct {
			Property string `xml:"property,attr"`
			Name     string `xml:"name,attr"`
			Content  string `xml:"content,attr"`
			Refines  string `xml:"refines,attr"`
			Value    string `xml:",chardata"`
		} `xml:"meta"`
	} `xml:"metadata"`
	Manifest struct {
		Item []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			MediaType  string `xml:"media-type,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"item"`
	} `xml:"manifest"`
}

type EpubMetadata struct {
	Title          string
	Creator        string
	Description    string
	Publisher      string
	Date           string
	Subjects       []string
	ISBN           string
	CoverPathInZip string
	CoverMediaType string
}

var (
	isbnTextPattern = regexp.MustCompile(`(?i)\b(?:ISBN(?:-1[03])?\s*[:：]?\s*)?([0-9Xx][0-9Xx\-\s]{8,}[0-9Xx])\b`)
	yearPattern     = regexp.MustCompile(`\b(19|20)\d{2}\b`)
)

// EpubPositionStride EPUB 가상 포지션 계산 단위 (6KB)
const EpubPositionStride = 6144

// CalculateEpubVirtualPositions EPUB의 HTML 파일들의 무압축 용량을 합산하여 가상 포지션을 계산합니다.
// 6KB = 1포지션 (약 2,000~2,200자 기준, 종이책 페이지 느낌 부여)
func CalculateEpubVirtualPositions(epubPath string) (int64, int, error) {
	r, err := zip.OpenReader(epubPath)
	if err != nil {
		return 0, 0, err
	}
	defer r.Close()

	// 1. container.xml에서 opf 경로 찾기
	pkg, err := readPackageInfo(r)
	if err != nil {
		return 0, 0, err
	}

	// 3. HTML/XHTML 파일들의 용량 합계 계산
	var totalBytes int64
	counted := make(map[*zip.File]bool)
	for _, item := range pkg.opf.Manifest.Item {
		mt := strings.ToLower(item.MediaType)
		if mt != "application/xhtml+xml" && mt != "text/html" {
			continue
		}
		if f := pkg.findFile(item.Href); f != nil && !counted[f] {
			counted[f] = true
			totalBytes += int64(f.UncompressedSize64)
		}
	}

	// 4. 가상 포지션 계산 (6KB = 1 position, 올림 처리, 최소 1)
	if totalBytes == 0 {
		return 0, 0, fmt.Errorf("no readable text content (HTML/XHTML) found or total bytes is 0")
	}

	totalPositions := int((totalBytes + EpubPositionStride - 1) / EpubPositionStride)
	return totalBytes, totalPositions, nil
}

// ExtractEpubMetadata OPF 기준 EPUB 메타데이터를 추출합니다.
func ExtractEpubMetadata(epubPath string) (*EpubMetadata, error) {
	r, err := zip.OpenReader(epubPath)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	pkg, err := readPackageInfo(r)
	if err != nil {
		return nil, err
	}
	opf := pkg.opf

	meta := &EpubMetadata{
		Title:       firstNonEmpty(opf.Metadata.Title),
		Creator:     firstNonEmpty(opf.Metadata.Creator),
		Description: firstNonEmpty(opf.Metadata.Description),
		Publisher:   firstNonEmpty(opf.Metadata.Publisher),
		Date:        firstNonEmpty(opf.Metadata.Date),
		Subjects:    nonEmptyList(opf.Metadata.Subject),
	}

	isbn := extractISBNFromIdentifiers(opf.Metadata.Identifier)
	if isbn == "" {
		isbn = extractISBNFromText(meta.Description)
	}
	meta.ISBN = isbn

	coverHref, coverMediaType := findCoverItem(opf)
	if coverHref != "" {
		if f := pkg.findCoverFile(coverHref); f != nil {
			meta.CoverPathInZip = f.Name
			meta.CoverMediaType = coverMediaType
		}
	}

	// 일부 EPUB은 식별자에 ISBN이 없어서 저작권 페이지에서 보강
	if meta.ISBN == "" {
		if fallbackISBN, ok := extractISBNFromLikelyFrontmatter(r); ok {
			meta.ISBN = fallbackISBN
		}
	}

	return meta, nil
}

// ExtractEpubCover EPUB 커버 이미지를 추출합니다.
// 반환값: image bytes, media type
func ExtractEpubCover(epubPath string) ([]byte, string, error) {
	r, err := zip.OpenReader(epubPath)
	if err != nil {
		return nil, "", err
	}
	defer r.Close()

	pkg, err := readPackageInfo(r)
	if err != nil {
		return nil, "", err
	}

	coverHref, coverMediaType := findCoverItem(pkg.opf)
	if coverHref == "" {
		return nil, "", fmt.Errorf("cover not found in epub metadata")
	}
	f := pkg.findCoverFile(coverHref)
	if f == nil {
		return nil, "", fmt.Errorf("cover file not found: %s", coverHref)
	}

	rc, err := f.Open()
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, "", err
	}
	return b, coverMediaType, nil
}

// epubPackage EPUB의 OPF와, OPF에 적힌 주소로 ZIP 안의 파일을 찾는 데 필요한 정보
type epubPackage struct {
	zip    *zip.ReadCloser
	opf    *OpfXml
	opfDir string
	files  map[string]*zip.File // indexZipFiles의 결과
}

// zipPaths 주소(href)가 가리킬 수 있는 ZIP 안의 이름을 찾아볼 순서대로 돌려준다.
// EPUB 안에 적힌 주소에서는 "ch one.xhtml"이 "ch%20one.xhtml"이므로 푼 이름을 먼저 찾는다.
// 이름에 실제로 "%20"이 들어 있는 책도 있어, 적힌 그대로의 이름이 그다음이다.
func zipPaths(dir, href string) []string {
	written := path.Join(dir, href)
	decodedHref, err := url.PathUnescape(href)
	if err != nil {
		return []string{written}
	}
	return []string{path.Join(dir, decodedHref), written}
}

// indexZipFiles ZIP 안의 파일을 path.Clean한 이름으로 찾을 수 있게 모은다. 폴더 항목은 뺀다.
func indexZipFiles(r *zip.ReadCloser) map[string]*zip.File {
	files := make(map[string]*zip.File, len(r.File))
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		name := path.Clean(f.Name)
		// "ch1.xhtml"과 "./ch1.xhtml"이 함께 있으면 앞의 것을 쓴다
		if files[name] == nil || f.Name == name {
			files[name] = f
		}
	}
	return files
}

// findZipFile 주소(href)가 가리키는 파일을 찾는다. 없으면 nil을 돌려준다.
func findZipFile(files map[string]*zip.File, dir, href string) *zip.File {
	for _, name := range zipPaths(dir, href) {
		if f := files[name]; f != nil {
			return f
		}
	}
	return nil
}

func (p *epubPackage) findFile(href string) *zip.File {
	return findZipFile(p.files, p.opfDir, href)
}

// findCoverFile 표지는 대소문자가 다르게 적힌 책도 있어, 정확히 맞는 파일이 없으면 대소문자를 무시하고 찾는다.
func (p *epubPackage) findCoverFile(href string) *zip.File {
	if f := p.findFile(href); f != nil {
		return f
	}
	for _, name := range zipPaths(p.opfDir, href) {
		// 여러 개가 맞으면 ZIP에서 앞선 것을 쓰도록, files가 아니라 ZIP의 순서대로 본다
		for _, f := range p.zip.File {
			if fileName := path.Clean(f.Name); p.files[fileName] == f && strings.EqualFold(fileName, name) {
				return f
			}
		}
	}
	return nil
}

func readPackageInfo(r *zip.ReadCloser) (*epubPackage, error) {
	var container ContainerXml
	cf, err := r.Open("META-INF/container.xml")
	if err != nil {
		return nil, fmt.Errorf("failed to open container.xml: %w", err)
	}
	defer cf.Close()

	if decodeErr := xml.NewDecoder(cf).Decode(&container); decodeErr != nil {
		return nil, fmt.Errorf("failed to decode container.xml: %w", decodeErr)
	}
	if len(container.Rootfiles.Rootfile) == 0 {
		return nil, fmt.Errorf("no rootfile found in container.xml")
	}

	files := indexZipFiles(r)
	opfPath := container.Rootfiles.Rootfile[0].FullPath
	opfFile := findZipFile(files, "", opfPath)
	if opfFile == nil {
		return nil, fmt.Errorf("opf file not found: %s", opfPath)
	}
	of, err := opfFile.Open()
	if err != nil {
		return nil, fmt.Errorf("failed to open opf file (%s): %w", opfPath, err)
	}
	defer of.Close()

	var opf OpfXml
	if err := xml.NewDecoder(of).Decode(&opf); err != nil {
		return nil, fmt.Errorf("failed to decode opf file: %w", err)
	}

	return &epubPackage{zip: r, opf: &opf, opfDir: path.Dir(path.Clean(opfFile.Name)), files: files}, nil
}

func firstNonEmpty(values []string) string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			return v
		}
	}
	return ""
}

func nonEmptyList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func extractISBNFromIdentifiers(identifiers []struct {
	ID     string `xml:"id,attr"`
	Scheme string `xml:"scheme,attr"`
	Value  string `xml:",chardata"`
}) string {
	for _, id := range identifiers {
		candidate := strings.TrimSpace(id.Value)
		if candidate == "" {
			continue
		}
		normalized := normalizeISBN(candidate)
		if normalized != "" {
			return normalized
		}
	}
	return ""
}

func normalizeISBN(raw string) string {
	m := isbnTextPattern.FindStringSubmatch(raw)
	if len(m) < 2 {
		return ""
	}
	candidate := strings.ToUpper(strings.TrimSpace(m[1]))
	candidate = strings.NewReplacer("-", "", " ", "").Replace(candidate)
	if len(candidate) == 10 || len(candidate) == 13 {
		return candidate
	}
	// YYYY 같은 숫자가 잘못 잡히는 경우 방지
	if yearPattern.MatchString(candidate) && len(candidate) < 10 {
		return ""
	}
	return ""
}

func extractISBNFromText(text string) string {
	return normalizeISBN(text)
}

func findCoverItem(opf *OpfXml) (string, string) {
	if opf == nil {
		return "", ""
	}
	itemsByID := make(map[string]struct {
		Href      string
		MediaType string
	})
	for _, item := range opf.Manifest.Item {
		itemsByID[item.ID] = struct {
			Href      string
			MediaType string
		}{Href: item.Href, MediaType: item.MediaType}
	}

	// EPUB3 표준: properties="cover-image"
	for _, item := range opf.Manifest.Item {
		if strings.Contains(strings.ToLower(item.Properties), "cover-image") {
			return item.Href, item.MediaType
		}
	}

	// EPUB2 관례: <meta name="cover" content="cover-id">
	for _, m := range opf.Metadata.Meta {
		if strings.EqualFold(strings.TrimSpace(m.Name), "cover") {
			coverID := strings.TrimSpace(m.Content)
			if coverID == "" {
				continue
			}
			if item, ok := itemsByID[coverID]; ok {
				return item.Href, item.MediaType
			}
		}
	}

	// fallback: id/href에 cover 문자열이 포함된 이미지
	for _, item := range opf.Manifest.Item {
		if !strings.HasPrefix(strings.ToLower(item.MediaType), "image/") {
			continue
		}
		idL := strings.ToLower(item.ID)
		hrefL := strings.ToLower(item.Href)
		if strings.Contains(idL, "cover") || strings.Contains(hrefL, "cover") {
			return item.Href, item.MediaType
		}
	}

	return "", ""
}

func extractISBNFromLikelyFrontmatter(r *zip.ReadCloser) (string, bool) {
	for _, f := range r.File {
		name := strings.ToLower(f.Name)
		if !strings.HasSuffix(name, ".html") && !strings.HasSuffix(name, ".xhtml") {
			continue
		}
		if !strings.Contains(name, "copyright") && !strings.Contains(name, "colophon") && !strings.Contains(name, "title") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		b, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			continue
		}
		if isbn := normalizeISBN(string(b)); isbn != "" {
			return isbn, true
		}
	}
	return "", false
}
