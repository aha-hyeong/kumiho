import { authAPI } from "../api/client";

/**
 * 파일을 내려받는다. 먼저 보내는 로그인 확인 요청이 실패하면 내려받지 않고 예외를 던진다.
 */
export const initiateDownload = async (url: string) => {
  // 브라우저가 직접 받는 파일은 토큰이 만료됐어도 갱신되지 않는다.
  // API를 한 번 불러, 만료됐으면 api 클라이언트가 토큰을 갱신하게 한다.
  await authAPI.me();

  // 토큰이 저장돼 있지 않으면 쿠키로 인증된다.
  const token = localStorage.getItem("access_token");
  const separator = url.includes("?") ? "&" : "?";

  // window.location으로 주소를 열면 그사이 다른 화면으로 옮겼을 때 Firefox가 그 화면의 요청을 모두 취소한다.
  const link = document.createElement("a");
  link.href = token ? `${url}${separator}token=${token}` : url;
  link.download = "";
  link.click();
};
