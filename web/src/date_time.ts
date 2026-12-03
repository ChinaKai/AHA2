export function formatDateTime(
  value?: string | number | Date | null,
  precision: "second" | "minute" | "clock" | "clock-seconds" = "second",
): string {
  if (value == null || value === "" || (typeof value === "string" && value.startsWith("0001-01-01"))) return "";
  const date = value instanceof Date ? value : new Date(value);
  if (!Number.isFinite(date.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  const clock = `${pad(date.getHours())}:${pad(date.getMinutes())}`;
  const seconds = `${clock}:${pad(date.getSeconds())}`;
  if (precision === "clock") return clock;
  if (precision === "clock-seconds") return seconds;
  const day = `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
  return `${day} ${precision === "minute" ? clock : seconds}`;
}
