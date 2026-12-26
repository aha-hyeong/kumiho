package handler

import (
	"bytes"
	"image"
	"image/jpeg"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/model"
)

// 책이나 외부에서 온 이미지를 보내는 라우트는 모두 같은 보안 헤더를 붙이고, 이미지 내용은 바꾸지 않아야 한다.
func TestImageRoutesSecurityHeaders(t *testing.T) {
	dir := t.TempDir()
	openCountedDB(t, filepath.Join(dir, "images.db"))
	h, app := newCoverTestApp(dir)
	for path, serve := range map[string]fiber.Handler{
		"/api/v1/pages/:id/image":                             h.GetPageImage,
		"/api/v1/chapters/:chapterId/pages/:pageNumber/image": h.PageImageByNumber,
	} {
		app.Get(path, func(c *fiber.Ctx) error {
			c.Locals("role", model.RoleMaster)
			return serve(c)
		})
	}

	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewGray(image.Rect(0, 0, 1, 1)), nil); err != nil {
		t.Fatal(err)
	}
	execCoverSQL(t, `INSERT INTO libraries(id,name,type) VALUES ('lib','Books','LOCAL')`)
	check := func(route, contentType, policy string, data []byte) {
		t.Run(route, func(t *testing.T) {
			response, err := app.Test(httptest.NewRequest("GET", "/api/v1/"+route, nil), 3000)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != 200 || (data != nil && !bytes.Equal(body, data)) {
				t.Fatalf("got status %d with body %q, want %q (read error %v)", response.StatusCode, body, data, err)
			}
			for name, want := range map[string]string{
				"Content-Type":            contentType,
				"X-Content-Type-Options":  "nosniff",
				"Content-Security-Policy": policy,
			} {
				if got := response.Header.Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
		})
	}
	for _, tt := range []struct {
		id, contentType, policy string
		data                    []byte
	}{
		{
			id:          "svg",
			contentType: "image/svg+xml",
			policy:      "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:",
			data:        []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>/* kept */</script><rect width="1" height="1"/></svg>`),
		},
		{id: "jpg", contentType: "image/jpeg", data: photo.Bytes()},
	} {
		path := filepath.Join(dir, "cover."+tt.id)
		if err := os.WriteFile(path, tt.data, 0o600); err != nil {
			t.Fatal(err)
		}
		execCoverSQL(t, `INSERT INTO series(id,library_id,title,path,thumbnail_path) VALUES (?,'lib',?,?,?)`, tt.id, tt.id, tt.id, path)
		execCoverSQL(t, `INSERT INTO volumes(id,series_id,title,path,volume_number,thumbnail_path) VALUES (?,?,?,?,1,?)`, tt.id, tt.id, tt.id, tt.id, path)
		execCoverSQL(t, `INSERT INTO chapters(id,volume_id,title,path,chapter_number) VALUES (?,?,?,?,1)`, tt.id, tt.id, tt.id, tt.id)
		execCoverSQL(t, `INSERT INTO pages(id,chapter_id,page_number,path,width,height) VALUES (?,?,1,?,1,1)`, tt.id, tt.id, path)

		for _, route := range []string{
			"series/" + tt.id + "/thumbnail",
			"volumes/" + tt.id + "/thumbnail",
			"chapters/" + tt.id + "/thumbnail",
			"pages/" + tt.id + "/image",
			"chapters/" + tt.id + "/pages/1/image",
		} {
			check(route, tt.contentType, tt.policy, tt.data)
		}
	}

	// PDF 페이지는 서버가 JPEG로 그려서 보내므로 내용은 비교하지 않는다.
	pdf, err := filepath.Abs(filepath.Join("testdata", "red-cover.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	execCoverSQL(t, `INSERT INTO chapters(id,volume_id,title,path,chapter_number) VALUES ('pdf','jpg','pdf',?,2)`, pdf)
	check("chapters/pdf/pages/1/image", "image/jpeg", "", nil)
}
