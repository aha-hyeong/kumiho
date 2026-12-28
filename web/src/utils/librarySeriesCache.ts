import type { Library } from "../stores/libraryStore";
import type { Series } from "../types/series";

export interface LibrarySeriesCacheEntry {
  library: Library;
  series: Series[];
  etag?: string;
  updatedAt: number;
}

const MAX_CACHED_LIBRARIES = 8;
const cache = new Map<string, LibrarySeriesCacheEntry>();

function makeCacheKey(userId: string | undefined, libraryId: string): string {
  return `${userId || "anon"}:${libraryId}`;
}

export function getCachedLibrarySeries(
  userId: string | undefined,
  libraryId: string,
): LibrarySeriesCacheEntry | undefined {
  const key = makeCacheKey(userId, libraryId);
  const entry = cache.get(key);
  if (!entry) return undefined;
  // Refresh LRU order
  cache.delete(key);
  cache.set(key, entry);
  return entry;
}

export function setCachedLibrarySeries(
  userId: string | undefined,
  libraryId: string,
  entry: Omit<LibrarySeriesCacheEntry, "updatedAt">,
): void {
  const key = makeCacheKey(userId, libraryId);
  cache.delete(key);
  cache.set(key, { ...entry, updatedAt: Date.now() });
  while (cache.size > MAX_CACHED_LIBRARIES) {
    const oldestKey = cache.keys().next().value;
    if (!oldestKey) break;
    cache.delete(oldestKey);
  }
}

export function invalidateCachedLibrarySeries(userId: string | undefined, libraryId?: string): void {
  if (!libraryId) {
    cache.clear();
    return;
  }
  cache.delete(makeCacheKey(userId, libraryId));
}

export function clearLibrarySeriesCache(): void {
  cache.clear();
}
