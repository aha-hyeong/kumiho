package util

import (
	"archive/zip"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type testEpub struct {
	container string // container.xml에 적는 OPF 주소
	opf       string // ZIP 안의 OPF 이름. 비워 두면 files에 직접 넣는다
	chapter   string // OPF에 적는 본문 주소
	cover     string // OPF에 적는 표지 주소
	files     map[string]string
}

// writeTestEpub reversed는 ZIP에 넣는 순서를 뒤집는다. 이름이 겹치는 파일이 어떤 순서로 있어도 결과가 같은지 볼 때 쓴다.
func writeTestEpub(t *testing.T, epub testEpub, reversed bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.epub")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(file)
	files := map[string]string{
		"META-INF/container.xml": fmt.Sprintf(`<container><rootfiles><rootfile full-path="%s"/></rootfiles></container>`, epub.container),
	}
	if epub.opf != "" {
		files[epub.opf] = fmt.Sprintf(`<package><manifest>
			<item id="c1" href="%s" media-type="application/xhtml+xml"/>
			<item id="img" href="%s" media-type="image/jpeg" properties="cover-image"/>
		</manifest></package>`, epub.chapter, epub.cover)
	}
	for name, content := range epub.files {
		files[name] = content
	}
	names := slices.Sorted(maps.Keys(files))
	if reversed {
		slices.Reverse(names)
	}
	for _, name := range names {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// OPF에 적힌 주소와 ZIP 안의 이름은 다를 수 있다. 어느 쪽으로 적힌 책이든 본문과 표지를 찾아야 한다.
func TestEpubFindsFilesListedInOPF(t *testing.T) {
	for _, tt := range []struct {
		name string
		epub testEpub
	}{
		{"plain names", testEpub{"OEBPS/content.opf", "OEBPS/content.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"OEBPS/ch1.xhtml": "chapter", "OEBPS/cover.jpg": "cover"}}},
		{"encoded spaces", testEpub{"OEBPS/content.opf", "OEBPS/content.opf", "ch%20one.xhtml", "my%20cover.jpg",
			map[string]string{"OEBPS/ch one.xhtml": "chapter", "OEBPS/my cover.jpg": "cover"}}},
		{"encoded Korean", testEpub{"OEBPS/content.opf", "OEBPS/content.opf", "%EB%B3%B8%EB%AC%B8.xhtml", "%ED%91%9C%EC%A7%80.jpg",
			map[string]string{"OEBPS/본문.xhtml": "chapter", "OEBPS/표지.jpg": "cover"}}},
		{"unencoded names", testEpub{"OEBPS/content.opf", "OEBPS/content.opf", "본문 1.xhtml", "표지 1.jpg",
			map[string]string{"OEBPS/본문 1.xhtml": "chapter", "OEBPS/표지 1.jpg": "cover"}}},
		{"percent sign that is not an encoding", testEpub{"content.opf", "content.opf", "50% off.xhtml", "50% off.jpg",
			map[string]string{"50% off.xhtml": "chapter", "50% off.jpg": "cover"}}},
		{"file really named %20", testEpub{"content.opf", "content.opf", "ch%20one.xhtml", "my%20cover.jpg",
			map[string]string{"ch%20one.xhtml": "chapter", "my%20cover.jpg": "cover"}}},
		{"encoded percent sign", testEpub{"content.opf", "content.opf", "ch%2520one.xhtml", "my%2520cover.jpg",
			map[string]string{"ch%20one.xhtml": "chapter", "my%20cover.jpg": "cover"}}},
		{"plus sign", testEpub{"content.opf", "content.opf", "C++%20one.xhtml", "C++%20cover.jpg",
			map[string]string{"C++ one.xhtml": "chapter", "C++ cover.jpg": "cover"}}},
		{"names starting with ./", testEpub{"content.opf", "./content.opf", "./ch%20one.xhtml", "./cover.jpg",
			map[string]string{"./ch one.xhtml": "chapter", "./cover.jpg": "cover"}}},
		{"decoded name wins when both exist", testEpub{"content.opf", "content.opf", "ch%20one.xhtml", "my%20cover.jpg",
			map[string]string{"ch one.xhtml": "chapter", "my cover.jpg": "cover", "ch%20one.xhtml": "wrong chapter", "my%20cover.jpg": "wrong cover"}}},
		{"decoded name exists only in different case", testEpub{"content.opf", "content.opf", "ch%20one.xhtml", "my%20cover.jpg",
			map[string]string{"ch%20one.xhtml": "chapter", "my%20cover.jpg": "cover", "Ch one.xhtml": "wrong chapter", "My cover.jpg": "wrong cover"}}},
		{"decoded OPF name exists only in different case", testEpub{"My%20Book/content.opf", "My%20Book/content.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"My%20Book/ch1.xhtml": "chapter", "My%20Book/cover.jpg": "cover", "my book/content.opf": "wrong OPF"}}},
		{"same name with and without ./", testEpub{"content.opf", "content.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"ch1.xhtml": "chapter", "./ch1.xhtml": "wrong chapter", "cover.jpg": "cover", "./cover.jpg": "wrong cover"}}},
		{"folder with the same name", testEpub{"content.opf", "content.opf", "ch%20one.xhtml", "Cover.jpg",
			map[string]string{"ch%20one.xhtml": "chapter", "ch one.xhtml/": "", "cover.JPG": "cover", "cover.jpg/": ""}}},
		{"folder with the same name as the OPF", testEpub{"Book%20One.opf", "Book%20One.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"ch1.xhtml": "chapter", "cover.jpg": "cover", "Book One.opf/": ""}}},
		{"cover in different case with and without ./", testEpub{"content.opf", "content.opf", "ch1.xhtml", "Cover.jpg",
			map[string]string{"ch1.xhtml": "chapter", "cover.jpg": "cover", "./cover.jpg": "wrong cover"}}},
		{"parent folder", testEpub{"OEBPS/package/content.opf", "OEBPS/package/content.opf", "../Text/ch%20one.xhtml", "../Images/my%20cover.jpg",
			map[string]string{"OEBPS/Text/ch one.xhtml": "chapter", "OEBPS/Images/my cover.jpg": "cover"}}},
		{"encoded OPF folder", testEpub{"My%20Book/content.opf", "My Book/content.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"My Book/ch1.xhtml": "chapter", "My Book/cover.jpg": "cover"}}},
		{"OPF folder really named %20", testEpub{"My%20Book/content.opf", "My%20Book/content.opf", "ch1.xhtml", "cover.jpg",
			map[string]string{"My%20Book/ch1.xhtml": "chapter", "My%20Book/cover.jpg": "cover"}}},
		{"cover in different case", testEpub{"content.opf", "content.opf", "ch1.xhtml", "Images/My%20Cover.JPG",
			map[string]string{"ch1.xhtml": "chapter", "images/my cover.jpg": "cover"}}},
	} {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reversed=%v", tt.name, reversed), func(t *testing.T) {
				path := writeTestEpub(t, tt.epub, reversed)

				totalBytes, positions, err := CalculateEpubVirtualPositions(path)
				if err != nil || totalBytes != int64(len("chapter")) || positions != 1 {
					t.Errorf("positions: got %d bytes, %d positions, error %v; want the chapter only", totalBytes, positions, err)
				}

				cover, mediaType, err := ExtractEpubCover(path)
				if err != nil || string(cover) != "cover" || mediaType != "image/jpeg" {
					t.Errorf("cover: got %q (%s), error %v", cover, mediaType, err)
				}
			})
		}
	}
}

// 표지 표시가 없는 책은 이름에 "cover"가 들어간 이미지를 표지로 쓴다. 이때 OPF가 있는 폴더의 이름은 보지 않는다.
func TestEpubCoverByNameIgnoresOPFFolder(t *testing.T) {
	path := writeTestEpub(t, testEpub{container: "Discover/content.opf", files: map[string]string{
		"Discover/content.opf": `<package><manifest>
			<item id="p1" href="page1.jpg" media-type="image/jpeg"/>
			<item id="p2" href="front%20cover.jpg" media-type="image/jpeg"/>
		</manifest></package>`,
		"Discover/page1.jpg":       "page",
		"Discover/front cover.jpg": "cover",
	}}, false)
	cover, _, err := ExtractEpubCover(path)
	if err != nil || string(cover) != "cover" {
		t.Errorf("got %q, error %v", cover, err)
	}
}

// 웹 뷰어는 ZIP 안의 이름을 대소문자까지 맞춰 찾는다. 대소문자가 다른 본문을 세면 열 수 없는 책이 목록에 나온다.
func TestEpubChapterNameIsCaseSensitive(t *testing.T) {
	path := writeTestEpub(t, testEpub{"content.opf", "content.opf", "Ch1.xhtml", "cover.jpg",
		map[string]string{"ch1.xhtml": "chapter", "cover.jpg": "cover"}}, false)
	if totalBytes, _, err := CalculateEpubVirtualPositions(path); err == nil {
		t.Errorf("got %d bytes, want an error", totalBytes)
	}
}

func TestEpubCountsChapterListedTwiceOnce(t *testing.T) {
	path := writeTestEpub(t, testEpub{container: "content.opf", files: map[string]string{
		"content.opf": `<package><manifest>
			<item id="c1" href="ch%20one.xhtml" media-type="application/xhtml+xml"/>
			<item id="c2" href="./ch one.xhtml" media-type="application/xhtml+xml"/>
		</manifest></package>`,
		"ch one.xhtml": "chapter",
	}}, false)
	totalBytes, _, err := CalculateEpubVirtualPositions(path)
	if err != nil || totalBytes != int64(len("chapter")) {
		t.Errorf("got %d bytes, error %v; want the chapter once", totalBytes, err)
	}
}
