import dayjs from "dayjs";
import relativeTime from "dayjs/plugin/relativeTime";

dayjs.extend(relativeTime);

/** "34s", "2m 10s", "1h 3m" — compact durations for tables and tiles. */
export function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "—";
  const totalSeconds = Math.floor(ms / 1000);
  if (totalSeconds < 1) return "<1s";
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) return seconds ? `${hours}h ${minutes}m ${seconds}s` : `${hours}h ${minutes}m`;
  if (minutes > 0) return seconds ? `${minutes}m ${seconds}s` : `${minutes}m`;
  return `${seconds}s`;
}

/** Milliseconds from `from` to `to` (or to now when `to` is null). Null while `from` is null. */
export function elapsedMs(from: string | null, to: string | null): number | null {
  if (!from) return null;
  const end = to ? dayjs(to) : dayjs();
  const ms = end.diff(dayjs(from));
  return ms < 0 ? 0 : ms;
}

/** The same span as {@link formatDuration}, for two job timestamps. */
export function formatElapsed(from: string | null, to: string | null): string {
  const ms = elapsedMs(from, to);
  return ms === null ? "—" : formatDuration(ms);
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(v < 10 ? 1 : 0)} ${units[i]}`;
}

/** US dollars from integer cents: 1234 → "$12.34". */
export function formatCents(cents: number): string {
  return `$${(cents / 100).toLocaleString(undefined, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  })}`;
}

export const fromNow = (iso: string | null) => (iso ? dayjs(iso).fromNow() : "—");
export const formatDateTime = (iso: string | null) =>
  iso ? dayjs(iso).format("MMM D, YYYY HH:mm") : "—";

export const formatTime = (iso: string) => dayjs(iso).format("HH:mm:ss");

/** "owner/name, other/*" → ["owner/name", "other/*"]: a comma-separated list field. */
export function parseList(input: string): string[] {
  return input
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part.length > 0);
}

/** The list back as editable text: ["main", "release"] → "main, release". */
export const formatList = (list: string[] | undefined | null): string =>
  (list ?? []).join(", ");

/** "8 GB" style memory; keeps the column narrow. */
export function formatMemory(memoryMb: number): string {
  return memoryMb % 1024 === 0 ? `${memoryMb / 1024} GB` : `${memoryMb} MB`;
}
