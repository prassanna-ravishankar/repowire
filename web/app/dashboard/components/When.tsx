import { timeAgo } from "../lib/utils";

/** A time as every view shows it: "5m ago", with the exact time on hover. */
export function When({ at }: { at?: string | null }) {
  if (!at) return <>—</>;
  return (
    <time dateTime={at} title={new Date(at).toLocaleString()}>
      {timeAgo(at)}
    </time>
  );
}
