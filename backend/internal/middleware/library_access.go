package middleware

import (
	"log"

	"github.com/gofiber/fiber/v2"

	"github.com/aha-hyeong/kumiho/backend/internal/model"
	"github.com/aha-hyeong/kumiho/backend/internal/repository"
	"github.com/aha-hyeong/kumiho/backend/internal/service"
)

// LibraryAccess 경로의 ID가 사용자에게 허용되지 않은 라이브러리에 속하면 요청을 막는 미들웨어.
// 그룹을 만든 직후 Use("/:id", ...)로 붙이면 그룹의 라우트가 모두 확인을 거친다.
// 없는 ID는 통과하므로 /search 같은 고정 경로에는 영향이 없다.
func (m *AuthMiddleware) LibraryAccess(resource repository.LibraryResource, param string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		id := c.Params(param)
		if id == "" {
			// 라우트에 없는 이름을 적은 경우다. 확인 없이 열리지 않도록 막는다.
			log.Printf("[LIBRARY_ACCESS] route %s has no parameter %q", c.Route().Path, param)
			return fiber.NewError(fiber.StatusInternalServerError, "failed to check permissions")
		}
		if err := CheckLibraryAccess(c, m.authService, resource, id); err != nil {
			return err
		}
		return c.Next()
	}
}

// CheckLibraryAccess 요청한 사용자가 리소스의 라이브러리에 접근할 수 없으면 403 오류를 돌려준다.
// 본문이나 쿼리로 받은 ID는 미들웨어가 볼 수 없으므로 핸들러에서 이 함수로 확인한다.
// 비어 있거나 없는 ID는 통과시켜 핸들러가 원래대로 응답하게 한다.
func CheckLibraryAccess(c *fiber.Ctx, authService *service.AuthService, resource repository.LibraryResource, id string) error {
	if id == "" || GetUserRole(c) == model.RoleMaster {
		return nil
	}
	hidden, err := authService.IsHiddenFromUser(GetUserID(c), resource, id)
	if err != nil {
		log.Printf("[LIBRARY_ACCESS] failed to check %s %s: %v", resource, id, err)
		return fiber.NewError(fiber.StatusInternalServerError, "failed to check permissions")
	}
	if hidden {
		return fiber.NewError(fiber.StatusForbidden, "access denied")
	}
	return nil
}
