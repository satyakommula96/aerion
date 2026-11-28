import { get } from 'svelte/store'
import { _ } from '$lib/i18n'
import { UndoByID } from '../../../wailsjs/go/app/App.js'
import { toasts, type ToastAction } from '../stores/toast'

/**
 * Toast actions offering Undo for one specific action.
 *
 * `undoId` comes from SetReadWithUndo / SetStarredWithUndo. Undo reverses
 * exactly that action — never a later one — so an older toast can't undo
 * something the user did afterwards. An empty ID (nothing changed) yields
 * no Undo button.
 *
 * `beforeUndo` runs just before the backend call — e.g. so the viewer can
 * tag the flag event the undo emits as its own; `onUndone` after success.
 */
export function undoToastActions(
  undoId: string,
  hooks: { beforeUndo?: () => void, onUndone?: () => void } = {},
): ToastAction[] {
  if (!undoId) return []
  const t = get(_)
  return [{
    label: t('common.undo'),
    onClick: async () => {
      try {
        hooks.beforeUndo?.()
        const description = await UndoByID(undoId)
        toasts.success(t('toast.undone', { values: { description } }))
        hooks.onUndone?.()
      } catch (err) {
        console.error('Undo failed:', err)
        toasts.error(t('toast.undoFailed'))
      }
    },
  }]
}
