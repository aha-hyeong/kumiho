package handler

import (
	"fmt"
	"log"
	"net/url"
	"path/filepath"

	"github.com/gofiber/fiber/v2"
)

// sendFile 디스크에 있는 파일을 응답으로 보낸다. c.SendFile을 직접 부르지 말고 이 함수를 쓴다.
// c.SendFile은 경로를 요청 주소로 해석해 '#'과 '?'에서 자르고 "%20" 같은 표기를 푼다. 경로를 그대로 넘기면
// 파일을 못 찾거나 엉뚱한 파일을 보내므로, 주소 형식으로 인코딩해서 넘긴다.
func sendFile(c *fiber.Ctx, path string) error {
	// 상대 경로를 넘기면 c.SendFile이 현재 폴더를 인코딩하지 않고 앞에 붙이므로, 먼저 절대 경로로 바꾼다
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}

	err = c.SendFile((&url.URL{Path: filepath.ToSlash(absPath)}).EscapedPath())
	if err == nil {
		// c.SendFile은 404일 때만 오류를 반환한다. 폴더면 302로 응답하고 오류를 반환하지 않는다
		switch status := c.Response().StatusCode(); status {
		case fiber.StatusOK, fiber.StatusPartialContent, fiber.StatusNotModified, fiber.StatusRequestedRangeNotSatisfiable:
			return nil
		default:
			err = fmt.Errorf("unexpected status %d", status)
		}
	}

	log.Printf("Failed to send file %s: %v", absPath, err)
	// c.SendFile의 오류 메시지와 폴더에 대한 리다이렉트 주소에는 서버의 전체 경로가 들어 있어 그대로 응답하지 않는다.
	// 첨부 파일 헤더가 남아 있으면 브라우저가 오류 내용을 보여 주지 않으므로 함께 지운다
	c.Response().Header.Del(fiber.HeaderLocation)
	c.Response().Header.Del(fiber.HeaderContentDisposition)
	return fiber.NewError(fiber.StatusNotFound, "file not found")
}
