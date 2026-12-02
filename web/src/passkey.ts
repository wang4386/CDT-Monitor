/* WebAuthn helpers shared by the login screen, admin settings and the
   backup tab's re-authentication ceremony. Moved verbatim from App.tsx. */
export function passkeyAvailable() { return location.protocol === 'https:' && window.isSecureContext && 'PublicKeyCredential' in window && 'credentials' in navigator }
function decodeBase64(value: unknown) { if (typeof value !== 'string') return value; const binary = atob(value.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - value.length % 4) % 4)); return Uint8Array.from(binary, (character) => character.charCodeAt(0)).buffer }
export function decodeRequestOptions(options: Record<string, unknown>): PublicKeyCredentialRequestOptions {
  const result: Record<string, unknown> = { ...options, challenge: decodeBase64(options.challenge) }
  if (Array.isArray(options.allowCredentials)) result.allowCredentials = options.allowCredentials.map((item) => ({ ...(item as Record<string, unknown>), id: decodeBase64((item as Record<string, unknown>).id) }))
  return result as unknown as PublicKeyCredentialRequestOptions
}
export function decodeCreationOptions(options: Record<string, unknown>): PublicKeyCredentialCreationOptions {
  const user = (options.user || {}) as Record<string, unknown>
  const result: Record<string, unknown> = { ...options, challenge: decodeBase64(options.challenge), user: { ...user, id: decodeBase64(user.id) } }
  if (Array.isArray(options.excludeCredentials)) result.excludeCredentials = options.excludeCredentials.map((item) => ({ ...(item as Record<string, unknown>), id: decodeBase64((item as Record<string, unknown>).id) }))
  return result as unknown as PublicKeyCredentialCreationOptions
}
function base64url(value: ArrayBuffer) { const bytes = new Uint8Array(value); let binary = ''; bytes.forEach((byte) => { binary += String.fromCharCode(byte) }); return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '') }
export function serializeCredential(credential: PublicKeyCredential) {
  const response = credential.response
  const payload: Record<string, unknown> = { id: credential.id, rawId: base64url(credential.rawId), type: credential.type, clientExtensionResults: credential.getClientExtensionResults(), response: { clientDataJSON: base64url(response.clientDataJSON) } }
  if (response instanceof AuthenticatorAttestationResponse) {
    payload.response = { ...payload.response as Record<string, unknown>, attestationObject: base64url(response.attestationObject), transports: response.getTransports?.() }
  } else if (response instanceof AuthenticatorAssertionResponse) {
    payload.response = { ...payload.response as Record<string, unknown>, authenticatorData: base64url(response.authenticatorData), signature: base64url(response.signature), userHandle: response.userHandle ? base64url(response.userHandle) : null }
  }
  return payload
}
