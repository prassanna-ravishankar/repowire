// A one-line preview of a markdown body: what the message says, without the
// markup that formats it. Full bodies render as markdown (MessageBody); rows,
// chips and labels show this. It reads the body with the same parser, so code
// keeps every character and only real markdown structure goes.

import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";

interface MdNode {
  type: string;
  value?: string;
  alt?: string | null;
  children?: MdNode[];
}

const parser = unified().use(remarkParse).use(remarkGfm);

// What a reader sees of each node: text and code as written, an image's alt
// text, raw HTML as its source (as MessageBody shows it); blocks, cells and
// line breaks read as spaces.
function words(node: MdNode, out: string[]) {
  switch (node.type) {
    case "text":
    case "inlineCode":
    case "code":
    case "html":
      out.push(node.value ?? "");
      return;
    case "image":
      out.push(node.alt ?? "");
      return;
    case "break":
    case "thematicBreak":
      out.push(" ");
      return;
  }
  // Inside a paragraph, heading or cell the words run on; between blocks
  // (and cells, rows, items) a space.
  const runOn = PHRASING.has(node.type);
  for (const child of node.children ?? []) {
    words(child, out);
    if (!runOn) out.push(" ");
  }
}

const PHRASING = new Set(["paragraph", "heading", "tableCell", "emphasis", "strong", "delete", "link", "linkReference"]);

/** The body as one plain line, cut at `max` characters with an ellipsis. */
export function plainPreview(markdown: string, max?: number): string {
  const out: string[] = [];
  words(parser.parse(markdown) as MdNode, out);
  const s = out.join("").replace(/\s+/g, " ").trim();
  return max !== undefined && s.length > max ? `${s.slice(0, max - 1)}…` : s;
}
