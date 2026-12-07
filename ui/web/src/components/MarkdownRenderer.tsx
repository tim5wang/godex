import ReactMarkdown from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";
import rehypeRaw from "rehype-raw";
import rehypeKatex from "rehype-katex";
import rehypeSanitize from "rehype-sanitize";
import "katex/dist/katex.min.css";
import { buildMarkdownSanitizeSchema } from "../lib/markdownSanitize";
import { DiagramBlock, type DiagramLanguage } from "./DiagramBlock";
import { normalizeMathDelimiters } from "./mathDelimiters";

interface MarkdownRendererProps {
  content: string;
  /** Optional resolver for image `src` URLs (e.g. workspace-relative paths in the Files panel). */
  resolveImageUrl?: (url: string) => string;
  /**
   * Optional link handler. Return true when the link was handled in place (the
   * conversation feed routes workspace files to the Files dock and http(s)
   * URLs to the Preview dock); return false/undefined and the anchor keeps its
   * default "open in a new window" behaviour.
   *
   * An injected handler owns the decision, so the anchor must not also open a
   * new window — otherwise one click would do both.
   */
  onOpenLink?: (href: string) => boolean | void;
}

const DIAGRAM_LANG: Record<string, DiagramLanguage> = {
  mermaid: "mermaid",
  plantuml: "plantuml",
  uml: "plantuml",
};

/**
 * Markdown renderer with:
 *   - safe raw-HTML support (rehype-raw + rehype-sanitize GitHub schema)
 *   - math formulas via KaTeX ($...$ inline, $$...$$ display; remark-math + rehype-katex)
 *     plus the LaTeX native delimiters \(...\) / \[...\], normalised to the `$`
 *     form before parsing (see mathDelimiters.ts)
 *   - fenced code blocks rendered as diagrams for ```mermaid / ```plantuml
 */
export function MarkdownRenderer({ content, resolveImageUrl, onOpenLink }: MarkdownRendererProps) {
  // remark-math only knows `$`, and markdown eats a `\(` escape before any
  // plugin sees it, so the rewrite has to happen on the raw source.
  const normalizedContent = normalizeMathDelimiters(content);
  return (
    <ReactMarkdown
      remarkPlugins={[remarkGfm, remarkMath, remarkBreaks]}
      rehypePlugins={[rehypeRaw, rehypeKatex, [rehypeSanitize, buildMarkdownSanitizeSchema()]]}
      urlTransform={
        resolveImageUrl
          ? (url, key) => (key === "src" ? resolveImageUrl(url) : url)
          : undefined
      }
      components={{
        a: ({ node: _node, href, onClick, ...props }) => {
          if (onOpenLink) {
            return (
              <a
                {...props}
                href={href}
                onClick={(event) => {
                  onClick?.(event);
                  if (event.defaultPrevented || !href) {
                    return;
                  }
                  // Modified clicks stay with the browser: a user asking for a new
                  // tab/window must not be hijacked into the in-app dock.
                  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
                    return;
                  }
                  if (onOpenLink(href)) {
                    event.preventDefault();
                  }
                }}
              />
            );
          }
          return (
            <a
              {...props}
              href={href}
              onClick={onClick}
              target="_blank"
              rel="noreferrer"
            />
          );
        },
        code: ({ node: _node, className, children, ...props }) => {
          const lang = extractDiagramLanguage(className);
          if (lang) {
            return <DiagramBlock language={lang} code={String(children ?? "").replace(/\n$/, "")} />;
          }
          return (
            <code className={className} {...props}>
              {children}
            </code>
          );
        },
      }}
    >
      {normalizedContent}
    </ReactMarkdown>
  );
}

/** Detect ```mermaid / ```plantuml / ```uml fenced blocks (className="language-mermaid"). */
function extractDiagramLanguage(className?: string): DiagramLanguage | null {
  if (typeof className !== "string") {
    return null;
  }
  const match = className.match(/language-([a-z]+)/);
  if (!match) {
    return null;
  }
  return DIAGRAM_LANG[match[1].toLowerCase()] ?? null;
}
