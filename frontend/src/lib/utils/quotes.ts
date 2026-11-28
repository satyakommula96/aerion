// Quoted-reply detection for the chat-style conversation view.
//
// In a chat view every reply would otherwise repeat the whole thread below
// it. These helpers find the quoted part so it can be hidden behind a
// "Show quoted text" toggle. They are heuristics over the markers common
// clients leave; the sanitizer keeps class and id attributes but strips
// blockquote's type="cite", so Apple Mail quotes are matched as blockquote.

// CSS (injected into the sandboxed body iframe) that hides quoted history.
export const HIDE_QUOTED_CSS = `
  .gmail_quote, .gmail_quote_container, .gmail_attr,
  .moz-cite-prefix, .moz-forward-container,
  .yahoo_quoted, .protonmail_quote,
  blockquote,
  #divRplyFwdMsg, #divRplyFwdMsg ~ *,
  #appendonsend, #appendonsend ~ *,
  #mail-editor-reference-message-container
  { display: none !important; }
`

const HTML_QUOTE_MARKERS = [
  'gmail_quote',
  'moz-cite-prefix',
  'moz-forward-container',
  'yahoo_quoted',
  'protonmail_quote',
  '<blockquote',
  'divRplyFwdMsg',
  'appendonsend',
  'mail-editor-reference-message-container',
]

// Lines that introduce a quoted reply in plain text, e.g.
// "On Mon, Jan 1, 2024 at 10:00 AM Alice <a@x> wrote:".
const ATTRIBUTION = /^\s*(On\b.*\bwrote:|.*\bwrote:\s*$|-{2,}\s*Original Message\s*-{2,}|_{5,})\s*$/i

/** Whether a message body appears to contain quoted earlier messages. */
export function hasQuotedContent(bodyHtml: string, bodyText: string): boolean {
  if (bodyHtml) {
    return HTML_QUOTE_MARKERS.some((m) => bodyHtml.includes(m))
  }
  return stripQuotedText(bodyText) !== bodyText
}

/**
 * Removes quoted history from a plain-text body: everything from the first
 * attribution line ("On … wrote:", "-----Original Message-----") or the
 * first run of "> " lines, when what follows is only quote. Returns the text
 * unchanged if nothing quoted is found or if removing it would leave nothing.
 */
export function stripQuotedText(text: string): string {
  if (!text) return text
  const lines = text.split('\n')

  let cut = -1
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (ATTRIBUTION.test(line)) {
      // "-----Original Message-----" / underscore separators start a quoted
      // block outright; an "On … wrote:" line must be followed by quote.
      if (!/wrote:\s*$/i.test(line) || nextNonBlankIsQuote(lines, i + 1)) {
        cut = i
        break
      }
    }
    if (/^\s*>/.test(line) && restIsQuoteOrBlank(lines, i)) {
      cut = i
      break
    }
  }
  if (cut <= 0) return text

  const kept = lines.slice(0, cut).join('\n').replace(/\s+$/, '')
  return kept.trim() ? kept : text
}

function nextNonBlankIsQuote(lines: string[], from: number): boolean {
  for (let i = from; i < lines.length; i++) {
    if (lines[i].trim() === '') continue
    return /^\s*>/.test(lines[i])
  }
  return false
}

function restIsQuoteOrBlank(lines: string[], from: number): boolean {
  for (let i = from; i < lines.length; i++) {
    const l = lines[i]
    if (l.trim() !== '' && !/^\s*>/.test(l)) return false
  }
  return true
}
