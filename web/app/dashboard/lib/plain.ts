// A one-line preview of a markdown body: what the message says, without the
// markers that format it. Full bodies render as markdown (MessageBody); rows,
// chips and labels show this.

const RULES: [RegExp, string][] = [
  [/^\s*(```|~~~).*$/gm, ""], // code fences
  [/!\[([^\]]*)\]\(([^)\s]*)[^)]*\)/g, "$1"], // images: their alt text
  [/\[([^\]]*)\]\(([^)\s]*)[^)]*\)/g, "$1"], // links: their text
  [/<((?:https?:|mailto:)[^>\s]+)>/gi, "$1"], // autolinks
  [/^\s{0,3}#{1,6}\s+/gm, ""], // headings
  [/^\s{0,3}>\s?/gm, ""], // blockquotes
  [/^\s*([-*+]|\d+[.)])\s+(\[[ xX]\]\s+)?/gm, ""], // list and task markers
  [/^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)+\|?\s*$/gm, ""], // table rules
  [/^\s{0,3}([-*_])(\s*\1){2,}\s*$/gm, ""], // thematic breaks
  [/\s*\|\s*/g, " "], // table pipes
  [/\*\*(?=\S)(.+?)(?<=\S)\*\*/g, "$1"], // bold
  [/(^|\W)__(?=\S)(.+?)(?<=\S)__(?!\w)/g, "$1$2"], // bold, underscores at word edges only
  [/\*(?=\S)(.+?)(?<=\S)\*/g, "$1"], // italic
  [/(^|\W)_(?=\S)(.+?)(?<=\S)_(?!\w)/g, "$1$2"], // italic, so peer_id stays
  [/~~(?=\S)(.+?)(?<=\S)~~/g, "$1"], // strikethrough
  [/`+([^`]+)`+/g, "$1"], // inline code
];

/** The body as one plain line, cut at `max` characters with an ellipsis. */
export function plainPreview(markdown: string, max?: number): string {
  let s = markdown;
  for (const [pattern, to] of RULES) s = s.replace(pattern, to);
  s = s.replace(/\s+/g, " ").trim();
  return max !== undefined && s.length > max ? `${s.slice(0, max - 1)}…` : s;
}
