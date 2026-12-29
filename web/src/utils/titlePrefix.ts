const LEADING_SEPARATORS_RE = /^[\s_\-.:/]+/;
const BOUNDARY_CHARS_RE = /^[\s_\-.:/[(~]/;

function extractFolderName(path?: string): string {
  if (!path) return "";
  const normalized = path.replace(/\\/g, "/").replace(/\/+$/, "");
  const idx = normalized.lastIndexOf("/");
  return idx >= 0 ? normalized.slice(idx + 1) : normalized;
}

function stripSinglePrefix(prefixRaw: string, titleRaw: string): string {
  const prefix = prefixRaw.normalize("NFC").trim();
  const title = titleRaw.normalize("NFC").trim();
  if (!prefix || !title) return titleRaw;

  const lowerPrefix = prefix.toLocaleLowerCase();
  const lowerTitle = title.toLocaleLowerCase();
  if (!lowerTitle.startsWith(lowerPrefix)) {
    return titleRaw;
  }

  const rest = title.slice(prefix.length);
  if (!rest || !BOUNDARY_CHARS_RE.test(rest)) {
    return titleRaw;
  }

  const cleaned = rest.replace(LEADING_SEPARATORS_RE, "").trim();
  if (!cleaned) {
    return titleRaw;
  }

  return cleaned;
}

/**
 * 시리즈 상세/볼륨 화면에서 시리즈명(또는 폴더명)과 중복되는 앞부분 접두사를
 * 표시용으로만 제거한다. DB 메타데이터(원본 파일명)는 유지된다.
 */
export function stripDuplicateSeriesPrefix(
  seriesTitle: string | undefined,
  itemTitle: string,
  seriesPath?: string,
): string {
  if (!itemTitle) return itemTitle;

  if (seriesTitle) {
    const stripped = stripSinglePrefix(seriesTitle, itemTitle);
    if (stripped !== itemTitle) {
      return stripped;
    }
  }

  const folderName = extractFolderName(seriesPath);
  if (folderName && folderName !== seriesTitle) {
    const stripped = stripSinglePrefix(folderName, itemTitle);
    if (stripped !== itemTitle) {
      return stripped;
    }
  }

  return itemTitle;
}
