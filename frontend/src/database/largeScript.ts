import type { LargeScriptOptions, LargeScriptProgress, LargeScriptReview } from '../../bindings/work-studio/internal/studio/models'

export function validScriptOptions(options: LargeScriptOptions) {
  const { profileId, batchSize, timeout } = options
  return !!profileId && Number.isInteger(batchSize) && batchSize >= 1 && batchSize <= 500 &&
    Number.isInteger(timeout) && timeout >= 1 && timeout <= 600
}

export function canRunScript(options: LargeScriptOptions, review: LargeScriptReview | undefined,
                             reviewed: boolean, confirmation: string, now = Date.now()) {
  return validScriptOptions(options) && reviewed && !!review?.grant && review.expiry > now && review.total > 0 &&
    review.profileId === options.profileId && review.batchSize === options.batchSize && review.timeout === options.timeout &&
    confirmation === review.confirmation && (!(review.production || review.dangerous > 0) || !!review.confirmation)
}

export function scriptPercent(p: LargeScriptProgress) {
  const [done, total] = p.status === 'checking' || !p.total || p.stage === '复核文件' ? [p.readBytes, p.bytes] : [p.committed, p.total]
  if (!total) return 0
  return Math.max(0, Math.min(100, Math.floor(100 * done / total)))
}
