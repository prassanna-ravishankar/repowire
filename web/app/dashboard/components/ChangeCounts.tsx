/**
 * "+120 −34", only the numbers tinted. The pair wraps as one, never "+120" on
 * one line and "−34" on the next. Shared with the done card.
 */
export function ChangeCounts({ changes }: { changes: { added: number; removed: number } }) {
  return (
    <span data-testid="change-counts" className="whitespace-nowrap tabular-nums">
      <span className="text-success">+{changes.added}</span>
      {"\u00a0"}
      <span className="text-danger">{"\u2212"}{changes.removed}</span>
    </span>
  );
}
