// Builds the outgoing message for the chat view's quick-reply bar.
//
// It mirrors what the full composer does for a reply so a quick reply is
// indistinguishable from one sent through the composer: the identity's
// signature is placed by the same rules (insertSignatureIntoContent), the
// user's text goes where the composer's cursor would be (top typing area),
// paragraph styles are applied, and remote images in the quote that were
// blocked for display are restored to their original URLs.
//
// It never handles signing/encryption: callers must hand off to the full
// composer whenever S/MIME or PGP could apply (see needsFullComposer).

// @ts-ignore - wailsjs path
import { smtp, account } from '../../../../wailsjs/go/models'
import { buildSignatureHtml, insertSignatureIntoContent, shouldAppendSignature, type ComposeMode } from '../composer/composerSignature'
import { addParagraphStyles, typedTextToEditorHtml, htmlToPlainText } from '../composer/composerUtils'

export type QuickReplyMode = 'reply' | 'reply-all'

/** Restore remote images blocked in the quote for display (same as the composer's send path). */
function restoreBlockedImages(html: string): string {
  return html.replace(
    /<img([^>]*)\sdata-original-src="([^"]+)"([^>]*)>/gi,
    (match, _before, originalSrc) =>
      match.replace(/src="[^"]*"/, `src="${originalSrc}"`).replace(/\s*data-original-src="[^"]*"/, ''),
  )
}

/**
 * Turns a PrepareReply() result into the message to send, with userText as
 * the reply. identity is the sending identity (matching prepared.from), or
 * undefined for none.
 */
export function buildQuickReply(
  prepared: smtp.ComposeMessage,
  userText: string,
  identity: account.Identity | undefined,
  mode: QuickReplyMode,
): smtp.ComposeMessage {
  let html = prepared.html_body || ''
  let signatureHtml = ''
  if (identity && shouldAppendSignature(identity, mode as ComposeMode)) {
    signatureHtml = buildSignatureHtml(identity)
    if (signatureHtml) {
      html = insertSignatureIntoContent(html, signatureHtml, mode as ComposeMode, identity.signaturePlacement || 'above')
    }
  }

  // The reply body starts with the composer's empty typing area ("<p></p>");
  // the user's text replaces it, exactly where the composer's cursor starts.
  const userHtml = typedTextToEditorHtml(userText)
  html = html.startsWith('<p></p>') ? userHtml + html.slice('<p></p>'.length) : userHtml + html
  html = restoreBlockedImages(addParagraphStyles(html))

  const signatureText = signatureHtml ? htmlToPlainText(signatureHtml).replace(/\u200B/g, '').trim() : ''
  const placementAbove = (identity?.signaturePlacement || 'above') === 'above'
  const parts = [userText.trim()]
  if (signatureText && placementAbove) parts.push(signatureText)
  let text = parts.join('\n\n') + (prepared.text_body || '')
  if (signatureText && !placementAbove) text += '\n\n' + signatureText

  return new smtp.ComposeMessage({ ...prepared, html_body: html, text_body: text })
}

/**
 * Whether the reply must go through the full composer instead: any S/MIME or
 * PGP "always" policy on the account (the composer applies those), or a
 * thread that is signed/encrypted. The quick reply bar never signs or
 * encrypts, so it must never send in those cases.
 */
export function needsFullComposer(
  policies: { smimeSign: string, smimeEncrypt: string, pgpSign: string, pgpEncrypt: string },
  threadIsSecure: boolean,
): boolean {
  if (threadIsSecure) return true
  return [policies.smimeSign, policies.smimeEncrypt, policies.pgpSign, policies.pgpEncrypt].includes('always')
}
