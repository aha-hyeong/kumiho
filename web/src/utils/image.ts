const API_BASE_URL = import.meta.env.VITE_API_URL || "/api/v1";

/**
 * 브라우저가 실제로 요청할 주소가 현재 페이지나 API와 같은 출처인지 확인합니다.
 */
const isOwnUrl = (url: string): boolean => {
  try {
    const { protocol, origin } = new URL(url, document.baseURI);
    // blob: 주소의 origin은 현재 페이지와 같으므로 프로토콜도 확인합니다.
    if (protocol !== "http:" && protocol !== "https:") return false;
    return origin === window.location.origin || origin === new URL(API_BASE_URL, document.baseURI).origin;
  } catch {
    return false;
  }
};

/**
 * 앱 자신의 이미지 주소에만 로그인 토큰을 붙이고, 외부 주소는 그대로 돌려줍니다.
 */
export const getAuthenticatedImageUrl = (url: string) => {
  const token = localStorage.getItem("access_token");
  if (!token) return url;
  const separator = url.includes("?") ? "&" : "?";
  // 주소 끝에 공백이 있으면 토큰을 붙인 뒤 호스트가 달라질 수 있어, 붙인 주소로 확인합니다.
  const authenticatedUrl = `${url}${separator}token=${token}`;
  return isOwnUrl(authenticatedUrl) ? authenticatedUrl : url;
};
