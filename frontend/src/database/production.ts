/** Explicit per-profile opt-in. Never infer write privileges from a name or colour. */
export function isProduction(profile: { id?: string; production?: boolean }) {
  return profile.production === true
}
