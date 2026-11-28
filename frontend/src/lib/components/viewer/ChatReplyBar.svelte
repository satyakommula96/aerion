<script lang="ts">
  // Quick-reply bar shown at the bottom of the chat-style conversation view.
  //
  // Sends a plain reply straight from the bar (same body, signature and
  // headers as the composer would produce — see quickReply.ts). Anything the
  // bar can't do safely or fully — signing/encryption policies, secure
  // threads, formatting, attachments — goes to the full composer with the
  // typed text carried over.
  import Icon from '@iconify/svelte'
  import { _ } from '$lib/i18n'
  import { toasts } from '$lib/stores/toast'
  // @ts-ignore - wailsjs path
  import { PrepareReply, SendMessage, GetIdentities, GetSMIMESignPolicy, GetSMIMEEncryptPolicy, GetPGPSignPolicy, GetPGPEncryptPolicy } from '../../../../wailsjs/go/app/App'
  // @ts-ignore - wailsjs path
  import { message as messageModels } from '../../../../wailsjs/go/models'
  import { buildQuickReply, needsFullComposer, type QuickReplyMode } from './quickReply'

  interface Props {
    /** The message being replied to (the latest in the thread). */
    target: messageModels.Message
    /** Whether any message in the thread is signed or encrypted. */
    threadIsSecure: boolean
    /** Open the full composer for this reply, pre-filled with `text`. */
    onOpenComposer: (mode: QuickReplyMode, messageId: string, text: string) => void
    /** Called after a successful send. */
    onSent?: () => void
  }

  let { target, threadIsSecure, onOpenComposer, onSent }: Props = $props()

  let text = $state('')
  let mode = $state<QuickReplyMode>('reply')
  let sending = $state(false)
  let textareaRef = $state<HTMLTextAreaElement | null>(null)

  // Keep the box sized to its content, up to a cap.
  $effect(() => {
    void text
    const el = textareaRef
    if (!el) return
    el.style.height = 'auto'
    el.style.height = Math.min(el.scrollHeight, 200) + 'px'
  })

  function openComposer() {
    onOpenComposer(mode, target.id, text)
  }

  async function send() {
    const body = text.trim()
    if (!body || sending) return
    sending = true
    try {
      const accountId = target.accountId
      const [smimeSign, smimeEncrypt, pgpSign, pgpEncrypt] = await Promise.all([
        GetSMIMESignPolicy(accountId),
        GetSMIMEEncryptPolicy(accountId),
        GetPGPSignPolicy(accountId),
        GetPGPEncryptPolicy(accountId),
      ])
      if (needsFullComposer({ smimeSign, smimeEncrypt, pgpSign, pgpEncrypt }, threadIsSecure)) {
        // Signing/encryption is the composer's job; never send unprotected.
        toasts.info($_('viewer.quickReplyNeedsComposer'))
        openComposer()
        return
      }

      const prepared = await PrepareReply(target.id, mode)
      const identities = await GetIdentities(accountId)
      const fromAddr = (prepared.from?.address || '').toLowerCase()
      const identity = identities?.find((i: any) => i.email?.toLowerCase() === fromAddr)

      await SendMessage(accountId, buildQuickReply(prepared, body, identity, mode))
      text = ''
      toasts.success($_('viewer.quickReplySent'))
      onSent?.()
    } catch (err) {
      console.error('Quick reply failed:', err)
      toasts.error($_('viewer.quickReplyFailed'))
    } finally {
      sending = false
    }
  }

  function handleKeydown(e: KeyboardEvent) {
    // Ctrl/Cmd+Enter sends; plain Enter inserts a newline (emails are
    // multi-line, unlike chat messages).
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault()
      send()
    }
  }
</script>

<div class="border-t border-border bg-background px-4 py-3">
  <div class="flex items-center gap-2 mb-2 text-xs">
    <div class="inline-flex rounded-md border border-border overflow-hidden" role="group" aria-label={$_('viewer.quickReplyMode')}>
      <button
        class="px-2 py-1 transition-colors {mode === 'reply' ? 'bg-primary text-primary-foreground' : 'hover:bg-muted text-muted-foreground'}"
        onclick={() => (mode = 'reply')}
        aria-pressed={mode === 'reply'}
      >{$_('viewer.reply')}</button>
      <button
        class="px-2 py-1 transition-colors {mode === 'reply-all' ? 'bg-primary text-primary-foreground' : 'hover:bg-muted text-muted-foreground'}"
        onclick={() => (mode = 'reply-all')}
        aria-pressed={mode === 'reply-all'}
      >{$_('viewer.replyAll')}</button>
    </div>
    <span class="text-muted-foreground truncate">
      {$_('viewer.quickReplyTo', { values: { name: target.fromName || target.fromEmail } })}
    </span>
  </div>
  <div class="flex items-end gap-2">
    <textarea
      bind:this={textareaRef}
      bind:value={text}
      onkeydown={handleKeydown}
      rows="1"
      disabled={sending}
      placeholder={$_('viewer.quickReplyPlaceholder')}
      class="flex-1 resize-none rounded-2xl border border-border bg-muted/30 px-4 py-2 text-sm text-foreground placeholder:text-muted-foreground focus:outline-none focus:ring-2 focus:ring-primary/40 disabled:opacity-60"
    ></textarea>
    <button
      class="p-2 rounded-full hover:bg-muted transition-colors"
      title={$_('viewer.quickReplyOpenComposer')}
      onclick={openComposer}
      disabled={sending}
    >
      <Icon icon="mdi:arrow-expand" class="w-5 h-5 text-muted-foreground" />
    </button>
    <button
      class="p-2 rounded-full bg-primary text-primary-foreground hover:bg-primary/90 transition-colors disabled:opacity-50"
      title={$_('viewer.quickReplySend')}
      onclick={send}
      disabled={sending || !text.trim()}
    >
      <Icon icon={sending ? 'mdi:loading' : 'mdi:send'} class="w-5 h-5 {sending ? 'animate-spin' : ''}" />
    </button>
  </div>
</div>
