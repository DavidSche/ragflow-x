/**
 * How old is the newest heartbeat? A bucket + a number, not a formatted string.
 *
 * The component keeps the translation (it needs `t`), this keeps the arithmetic — which is
 * the part with boundaries worth testing: 59s is "seconds", 60s is "1 minute", and a negative
 * age (clock skew between the host and the reader) is "0", never "-3 分钟前".
 */
export type AgeBucket = { unit: "seconds" | "minutes" | "hours" | "days"; n: number };

export function ageBucket(sec: number): AgeBucket {
  const n = Number.isFinite(sec) ? Math.max(0, Math.round(sec)) : 0;
  if (n < 60) return { unit: "seconds", n };
  if (n < 3600) return { unit: "minutes", n: Math.floor(n / 60) };
  if (n < 86400) return { unit: "hours", n: Math.floor(n / 3600) };
  return { unit: "days", n: Math.floor(n / 86400) };
}
