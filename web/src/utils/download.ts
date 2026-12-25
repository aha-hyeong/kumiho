import { api } from "../api/client";

/**
 * 파일을 내려받는다. 서버가 거절하거나 서버에 연결할 수 없으면 내려받지 않고 예외를 던진다.
 */
export const initiateDownload = async (url: string) => {
  // 브라우저가 직접 받으면 만료된 토큰이 갱신되지 않고, 서버가 거절해도 앱은 알 수 없다.
  // 그래서 api 클라이언트로 같은 주소를 먼저 확인한다. url에 API 주소가 이미 들어 있어 baseURL은 비운다.
  await api.head(url, { baseURL: "" });

  // 토큰이 저장돼 있지 않으면 쿠키로 인증된다.
  const token = localStorage.getItem("access_token");
  const separator = url.includes("?") ? "&" : "?";

  // window.location으로 주소를 열면 그사이 다른 화면으로 옮겼을 때 Firefox가 그 화면의 요청을 모두 취소한다.
  const link = document.createElement("a");
  link.href = token ? `${url}${separator}token=${token}` : url;
  link.download = "";
  link.click();
};
