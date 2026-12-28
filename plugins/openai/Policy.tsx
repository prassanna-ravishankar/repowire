import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

export default function Policy({ body }: { body: string }) {
  return (
    <main className="min-h-screen bg-page text-fg">
      <div className="mx-auto max-w-3xl px-6 py-10 md:py-16">
        <nav className="mb-12 flex flex-wrap items-center gap-4 text-sm" aria-label="Repowire">
          <a className="mr-auto text-lg font-semibold" href="/">Repowire</a>
          <a href="/privacy">Privacy</a>
          <a href="/terms">Terms</a>
          <a href="/support">Support</a>
        </nav>
        <article className="prose max-w-none break-words text-fg prose-headings:text-fg prose-a:text-accent prose-strong:text-fg prose-code:text-fg prose-th:text-fg prose-td:align-top prose-h1:text-3xl md:prose-h1:text-4xl">
          <Markdown remarkPlugins={[remarkGfm]}>{body}</Markdown>
        </article>
      </div>
    </main>
  );
}
