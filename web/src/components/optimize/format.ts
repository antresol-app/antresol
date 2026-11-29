// How the optimizer's numbers and codes read. The totals as one line: «Освобождено 12 ГБ · ещё 3 ГБ освободится 5 декабря».
// Only the saving counts, never an original's whole size: while the original is kept the disk holds both files.
import { ApiError, errorText } from '../../api/client'
import { OPTIMIZE_CONFLICTS, type OptimizeTotals } from '../../api/optimize'
import { locale, type Key, type TFunction } from '../../i18n'
import { formatSize } from '../../state/format'

export function totalsLine(totals: OptimizeTotals, t: TFunction): string {
  const { freed, pendingSaving, nextPurge } = totals
  const soon = pendingSaving > 0 && nextPurge
  if (freed <= 0 && !soon) return t('optimize.totals.none')
  if (soon) {
    const date = new Date(nextPurge).toLocaleDateString(locale(), { day: 'numeric', month: 'long' })
    const pending = formatSize(pendingSaving)
    return freed > 0 ? t('optimize.totals.pending', { freed: formatSize(freed), pending, date }) : t('optimize.totals.soon', { pending, date })
  }
  return t('optimize.totals', { freed: formatSize(freed) })
}

/** A skip or failure code in words; a code this app does not know yet is shown as it is. */
export function reasonText(code: string, t: TFunction): string {
  const words = t(`optimize.skip.${code}` as Key)
  return words === `optimize.skip.${code}` ? code : words
}

/** What went wrong with an action on a job: the server's code in words, else its text. */
export function actionError(e: unknown, t: TFunction): string {
  if (e instanceof ApiError && (OPTIMIZE_CONFLICTS as readonly string[]).includes(e.message)) return t(`optimize.error.${e.message}` as Key)
  return errorText(e, t('optimize.history.actionFailed'))
}
