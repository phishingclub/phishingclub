// Passkey (WebAuthn) calls of the browser. The server sends the options as
// JSON with binary values as base64url text, and reads the answer the same way.

/** true when this browser can use passkeys on this page */
export const passkeySupported = () =>
	typeof window !== 'undefined' &&
	!!window.PublicKeyCredential &&
	!!window.isSecureContext &&
	!!navigator.credentials;

/**
 * base64url text, with or without padding, to an ArrayBuffer
 * @param {string} value
 * @returns {ArrayBuffer}
 */
const fromBase64url = (value) => {
	const base64 = String(value).replace(/-/g, '+').replace(/_/g, '/');
	const padded = base64 + '='.repeat((4 - (base64.length % 4)) % 4);
	const binary = atob(padded);
	const bytes = new Uint8Array(binary.length);
	for (let i = 0; i < binary.length; i++) {
		bytes[i] = binary.charCodeAt(i);
	}
	return bytes.buffer;
};

/**
 * an ArrayBuffer to base64url text without padding
 * @param {ArrayBuffer|null|undefined} buffer
 * @returns {string}
 */
const toBase64url = (buffer) => {
	if (!buffer) return '';
	const bytes = new Uint8Array(buffer);
	let binary = '';
	for (let i = 0; i < bytes.length; i++) {
		binary += String.fromCharCode(bytes[i]);
	}
	return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
};

/** the message shown when the browser call fails */
const passkeyError = (e) => {
	const name = e?.name ?? '';
	if (name === 'NotAllowedError' || name === 'AbortError') {
		return new Error('Passkey request was cancelled or timed out');
	}
	if (name === 'InvalidStateError') {
		return new Error('This passkey is already registered');
	}
	if (name === 'SecurityError') {
		return new Error('Passkeys can not be used on this address');
	}
	if (name === 'NotSupportedError') {
		return new Error('No supported passkey found on this device');
	}
	return new Error('Passkey request failed');
};

const credentialList = (list) =>
	Array.isArray(list) ? list.map((c) => ({ ...c, id: fromBase64url(c.id) })) : list;

/**
 * Makes a new passkey from the server CredentialCreation options.
 * @param {{publicKey: object}} options
 * @returns {Promise<object>} the credential as JSON for the server
 */
export const createPasskey = async (options) => {
	const src = options?.publicKey;
	if (!src) throw new Error('Passkey request failed');
	const publicKey = {
		...src,
		challenge: fromBase64url(src.challenge),
		user: { ...src.user, id: fromBase64url(src.user.id) }
	};
	if (src.excludeCredentials) {
		publicKey.excludeCredentials = credentialList(src.excludeCredentials);
	}
	let cred;
	try {
		cred = await navigator.credentials.create({ publicKey });
	} catch (e) {
		throw passkeyError(e);
	}
	if (!cred) throw new Error('Passkey request was cancelled or timed out');
	const response = cred.response;
	return {
		id: cred.id,
		rawId: toBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? null,
		clientExtensionResults: cred.getClientExtensionResults(),
		response: {
			clientDataJSON: toBase64url(response.clientDataJSON),
			attestationObject: toBase64url(response.attestationObject),
			transports: response.getTransports?.() ?? []
		}
	};
};

/**
 * Signs in with a passkey from the server CredentialAssertion options.
 * @param {{publicKey: object}} options
 * @returns {Promise<object>} the assertion as JSON for the server
 */
export const getPasskey = async (options) => {
	const src = options?.publicKey;
	if (!src) throw new Error('Passkey request failed');
	const publicKey = {
		...src,
		challenge: fromBase64url(src.challenge)
	};
	if (src.allowCredentials) {
		publicKey.allowCredentials = credentialList(src.allowCredentials);
	}
	let cred;
	try {
		cred = await navigator.credentials.get({ publicKey });
	} catch (e) {
		throw passkeyError(e);
	}
	if (!cred) throw new Error('Passkey request was cancelled or timed out');
	const response = cred.response;
	return {
		id: cred.id,
		rawId: toBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment ?? null,
		clientExtensionResults: cred.getClientExtensionResults(),
		response: {
			clientDataJSON: toBase64url(response.clientDataJSON),
			authenticatorData: toBase64url(response.authenticatorData),
			signature: toBase64url(response.signature),
			userHandle: response.userHandle ? toBase64url(response.userHandle) : null
		}
	};
};
