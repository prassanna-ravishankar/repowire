"use client";

// Every message body, the human's own included, rendered one way on every
// surface, as the app renders it: GitHub-flavoured markdown (tables,
// strikethrough, task lists, blockquotes, rules, headings sized for a bubble),
// with line breaks kept as written. Two exceptions: an image is a link, never
// fetched (message text doesn't load remote content), and raw HTML shows as
// its text (react-markdown escapes it; nothing here adds rehype-raw). Only
// http, https and mailto links open.

import { createContext, useContext, type ReactNode } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { cn } from "../lib/utils";

const OPENS = /^(https?:|mailto:)/i;

/** A URL that opens, or "" (shown as text, not a link). */
export function openableUrl(url: string): string {
  return OPENS.test(url.trim()) ? url.trim() : "";
}

/** Inside a link already: an image there is named, not linked again. */
const InLink = createContext(false);

function Link({ href, children }: { href?: string; children?: ReactNode }) {
  if (!href) return <span>{children}</span>;
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      <InLink.Provider value={true}>{children}</InLink.Provider>
    </a>
  );
}

// An image is a link to it, named by its alt text (else its URL); never
// loaded. Inside a link (a linked badge), the outer link is its destination.
function Image({ src, alt }: { src?: unknown; alt?: string }) {
  const inLink = useContext(InLink);
  const href = typeof src === "string" ? src : "";
  if (inLink) return <span>{alt || href}</span>;
  return <Link href={href || undefined}>{alt || href}</Link>;
}

const COMPONENTS: Components = {
  a: ({ href, children }) => <Link href={href}>{children}</Link>,
  img: ({ src, alt }) => <Image src={src} alt={alt} />,
};

export function MessageBody({ text, className }: { text: string; className?: string }) {
  return (
    <div
      data-testid="message-body"
      className={cn(
        "prose prose-sm max-w-none break-words [overflow-wrap:anywhere]",
        "[&_pre]:overflow-x-auto [&_table]:block [&_table]:max-w-full [&_table]:overflow-x-auto",
        // Headings sized for a bubble, as the app sizes them: h1 1.25x the
        // text, h2 1.15x, h3 1.05x, h4 to h6 bold at text size.
        "[&_:is(h1,h2,h3,h4,h5,h6)]:my-1 [&_:is(h1,h2,h3,h4,h5,h6)]:font-semibold [&_:is(h1,h2,h3,h4,h5,h6)]:leading-snug [&_h1]:text-[1.25em] [&_h2]:text-[1.15em] [&_h3]:text-[1.05em] [&_:is(h4,h5,h6)]:text-[1em]",
        // Task lists: their boxes, checked or not, without bullets.
        "[&_li:has(>input[type=checkbox])]:list-none [&_input[type=checkbox]]:mr-1.5",
        className,
      )}
    >
      <ReactMarkdown remarkPlugins={[remarkGfm, remarkBreaks]} urlTransform={openableUrl} components={COMPONENTS}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
