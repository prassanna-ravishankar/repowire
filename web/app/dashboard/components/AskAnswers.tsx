import { cn } from "../lib/utils";
import { askAnswers, type AskAnswer, type AskShape } from "../lib/askAnswers";

/** An open ask's quick answers as chips: the same set wherever the ask shows. */
export function AskAnswers({
  ask,
  pending,
  onAnswer,
  className,
}: {
  ask: AskShape;
  pending: boolean;
  onAnswer: (answer: AskAnswer) => void;
  className?: string;
}) {
  return (
    <div role="group" aria-label="Quick answers" className={cn("flex flex-wrap gap-2", className)}>
      {askAnswers(ask).map((answer) => (
        <button
          key={answer.option_id ?? answer.outcome ?? answer.title}
          type="button"
          disabled={pending}
          title={answer.hint}
          onClick={() => onAnswer(answer)}
          className={cn(
            "rounded-full border px-3 py-1 font-mono text-[11px] font-semibold transition-colors disabled:opacity-50",
            answer.danger ? "border-danger/50 text-danger hover:bg-danger/10" : "border-outline/50 text-on-surface hover:bg-surface-container-high",
          )}
        >
          {answer.title}
        </button>
      ))}
    </div>
  );
}
