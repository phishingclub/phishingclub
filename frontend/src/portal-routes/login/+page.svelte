<script>
	// Portal sign in. Steps: password, then the second factor, a passkey or a
	// TOTP code (or its setup on the first sign in). A temporary password from
	// the operator is renewed after the second factor when one is set up, else
	// before the setup; the page follows
	// the next step the server answers. SSO is a browser navigation; its
	// callback comes back here with a step or an error code in the query. On
	// the shared login host the company is not known before sign in: the
	// username picks it for the password, a typed email picks the SSO.
	import { onMount, tick } from 'svelte';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { portalApi, ssoLoginURL, isSSOLoginURL } from '$lib/api/portalApi.js';
	import {
		portalBranding,
		loadPortalBranding,
		slotImage,
		slotDisplay,
		PORTAL_SLOT
	} from '$lib/portal/branding.js';
	import { portalSession, loadPortalSession } from '$lib/portal/session.js';
	import PortalBrandingImage from '$lib/components/portal/PortalBrandingImage.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import ToolTip from '$lib/components/ToolTip.svelte';
	import Button from '$lib/components/Button.svelte';
	import ThemeToggle from '$lib/components/ThemeToggle.svelte';
	import { addToast } from '$lib/store/toast';
	import { createPasskey, getPasskey, passkeySupported } from '$lib/utils/webauthn.js';

	const STEPS = ['password', 'totp', 'totp_setup', 'password_renew'];
	const MIN_PASSWORD = 15;
	const MAX_PASSWORD = 65;

	const SSO_ERRORS = {
		no_account: 'No portal account for this user',
		email_not_verified: 'Email not verified by your identity provider',
		no_email: 'No email from your identity provider',
		mfa_required: 'MFA not confirmed by your identity provider',
		expired: 'Sign in timed out, try again',
		provider_error: 'Identity provider not reachable',
		sso_disabled: 'SSO is turned off',
		failed: 'SSO sign in failed',
		email_domain_mismatch: 'Account not in this organization'
	};

	let step = $state('password');
	let error = $state('');
	let notice = $state('');
	let isSubmitting = $state(false);

	let username = $state('');
	let password = $state('');
	let isPasswordShown = $state(false);
	let code = $state('');
	let newPassword = $state('');
	let newPasswordRepeat = $state('');
	let isNewPasswordShown = $state(false);
	let isRepeatPasswordShown = $state(false);

	let setup = $state.raw(null);
	let setupError = $state('');

	let firstField = $state.raw();

	const browserSupportsPasskeys = passkeySupported();
	// the second factors of the totp step; null while loading
	let mfaOptions = $state.raw(null);
	let mfaLoadError = $state('');
	// a passkey challenge fetched ahead, so the browser prompt opens right on the click
	let passkeyChallenge = $state.raw(null);
	let isPasskeyRunning = $state(false);
	// the totp_setup step: '' while choosing, 'passkey' or 'app'
	let setupMethod = $state('');

	// email first SSO on the shared login host
	let ssoEmail = $state('');
	let discovered = $state.raw(null);
	let discoveredFor = $state('');
	let isDiscovering = $state(false);
	let discoverError = $state('');

	const branding = $derived($portalBranding);
	const sso = $derived(branding.sso);
	const discovery = $derived(sso.enabled && sso.discover);
	// a typed email that differs from the one asked about drops the answer
	$effect.pre(() => {
		if (discovered && ssoEmail.trim().toLowerCase() !== discoveredFor) {
			discovered = null;
			discoverError = '';
		}
	});
	const ssoOnlyHere = $derived(
		discovery ? !!discovered?.available && !!discovered?.ssoOnly : sso.ssoOnly
	);
	const loginLogo = $derived(slotImage(branding, PORTAL_SLOT.loginLogo));
	const sideImage = $derived(
		branding.loginSideImageHidden ? '' : slotImage(branding, PORTAL_SLOT.loginSideImage)
	);

	// submit handlers that stop the browser from posting the form
	const onSubmit = (handler) => (e) => {
		e.preventDefault();
		handler(e);
	};

	const focusFirst = async () => {
		await tick();
		firstField?.focus();
	};

	const goToStep = async (next) => {
		error = '';
		code = '';
		step = next;
		passkeyChallenge = null;
		if (next === 'totp') {
			await loadMFA();
		}
		if (next === 'totp_setup') {
			setupMethod = '';
			if (browserSupportsPasskeys) {
				preparePasskey('totp_setup');
			} else {
				await chooseApp();
			}
		}
		focusFirst();
	};

	// a next value from the server; done means the session is full
	const follow = async (next) => {
		if (next === 'done') {
			await loadPortalSession();
			// the shared login host now answers the branding of the company
			if ($portalBranding.sharedHost) {
				await loadPortalBranding({ reload: true });
			}
			goto('/dashboard/', { replaceState: true });
			return;
		}
		if (STEPS.includes(next)) {
			// on the shared login host the steps after the password show the
			// branding of the user's company
			if ($portalBranding.sharedHost && step === 'password') {
				loadPortalBranding({ reload: true });
			}
			await goToStep(next);
			return;
		}
		error = 'Unknown error';
	};

	const messageFor = (res, fallback) => {
		const serverText = res.error && res.error !== 'invalid JSON in response' ? res.error : '';
		// 429 is the rate limit (no JSON body), too many wrong codes, or busy password hashing
		if (res.statusCode === 429) return serverText || 'Too many attempts, try again later';
		if (res.statusCode >= 500 || !res.statusCode) return 'Something went wrong, try again';
		return serverText || fallback;
	};

	// a pending step that answers 401 has run out, so the user starts over
	const expired = (res) => {
		if (res.statusCode !== 401 || step === 'password') return false;
		step = 'password';
		password = '';
		error = '';
		notice = 'Sign in timed out';
		if ($portalBranding.sharedHost) {
			loadPortalBranding({ reload: true });
		}
		focusFirst();
		return true;
	};

	const run = async (call, fallback) => {
		if (isSubmitting) return;
		isSubmitting = true;
		error = '';
		try {
			const res = await call();
			if (expired(res)) return;
			if (!res.success) {
				error = messageFor(res, fallback);
				// a failed password ends any earlier login step, so the shared
				// login host answers the global branding again
				if (step === 'password' && $portalBranding.sharedHost) {
					loadPortalBranding({ reload: true });
				}
				return;
			}
			notice = '';
			await follow(res.data?.next);
		} catch (e) {
			console.error('sign in failed', e);
			error = 'Something went wrong, try again';
		} finally {
			isSubmitting = false;
		}
	};

	const submitPassword = () =>
		run(() => portalApi.login.password(username.trim(), password), 'Invalid credentials');

	const submitTOTP = () => run(() => portalApi.login.totp(code.trim()), 'Invalid code');

	// fetches a passkey challenge for the step, used once
	const preparePasskey = async (forStep) => {
		passkeyChallenge = null;
		try {
			const res =
				forStep === 'totp'
					? await portalApi.login.passkeyBegin()
					: await portalApi.login.passkeySetupBegin();
			if (step !== forStep || expired(res)) return;
			if (res.success && res.data?.ceremony && res.data?.options) {
				passkeyChallenge = res.data;
			}
		} catch (e) {
			console.error('failed to start the passkey', e);
		}
	};

	const loadMFA = async () => {
		mfaOptions = null;
		mfaLoadError = '';
		try {
			const res = await portalApi.login.mfa();
			if (expired(res)) return;
			if (!res.success || !res.data) {
				mfaLoadError = messageFor(res, 'Sign in options failed to load');
				return;
			}
			mfaOptions = { totp: res.data.totp === true, passkey: res.data.passkey === true };
			if (mfaOptions.passkey && browserSupportsPasskeys) {
				preparePasskey('totp');
			}
		} catch (e) {
			console.error('failed to load the sign in options', e);
			mfaLoadError = 'Sign in options failed to load';
		}
	};

	// runs the browser passkey prompt and sends the answer, for the sign in
	// or for the setup
	const submitPasskey = async () => {
		if (isSubmitting || isPasskeyRunning) return;
		const forStep = step;
		isPasskeyRunning = true;
		error = '';
		try {
			let challenge = passkeyChallenge;
			passkeyChallenge = null;
			if (!challenge) {
				await preparePasskey(forStep);
				challenge = passkeyChallenge;
				passkeyChallenge = null;
			}
			if (step !== forStep) return;
			if (!challenge) {
				error = 'Passkey not available, try again';
				return;
			}
			let credential;
			try {
				credential =
					forStep === 'totp'
						? await getPasskey(challenge.options)
						: await createPasskey(challenge.options);
			} catch (e) {
				error = e?.message || 'Passkey request failed';
				preparePasskey(forStep);
				return;
			}
			isPasskeyRunning = false;
			await run(
				() =>
					forStep === 'totp'
						? portalApi.login.passkey(challenge.ceremony, credential)
						: portalApi.login.passkeySetup(challenge.ceremony, '', credential),
				'Invalid passkey'
			);
			if (step === forStep && error) {
				preparePasskey(forStep);
			}
		} finally {
			isPasskeyRunning = false;
		}
	};

	const chooseApp = async () => {
		error = '';
		setupMethod = 'app';
		code = '';
		await loadSetup();
		focusFirst();
	};

	const chooseMethods = () => {
		error = '';
		setupMethod = '';
		code = '';
		if (!passkeyChallenge) {
			preparePasskey('totp_setup');
		}
		focusFirst();
	};

	const submitDiscover = async () => {
		const email = ssoEmail.trim();
		if (isDiscovering || !email) return;
		isDiscovering = true;
		discoverError = '';
		discovered = null;
		try {
			const res = await portalApi.sso.discover(email);
			if (!res.success || !res.data) {
				discoverError = messageFor(res, 'Something went wrong, try again');
				return;
			}
			const d = res.data;
			const available = d.available === true && isSSOLoginURL(d.loginURL);
			discovered = {
				available,
				label: available ? d.label || 'Sign in with SSO' : '',
				ssoOnly: available && d.ssoOnly === true,
				loginURL: available ? d.loginURL : ''
			};
			discoveredFor = email.toLowerCase();
		} catch (e) {
			console.error('SSO discover failed', e);
			discoverError = 'Something went wrong, try again';
		} finally {
			isDiscovering = false;
		}
	};

	const submitSetup = () => run(() => portalApi.login.totpSetupVerify(code.trim()), 'Invalid code');

	const submitRenew = () => {
		if (newPassword.length < MIN_PASSWORD || newPassword.length > MAX_PASSWORD) {
			error = `Use ${MIN_PASSWORD} to ${MAX_PASSWORD} characters`;
			return;
		}
		if (newPassword !== newPasswordRepeat) {
			error = 'Passwords do not match';
			return;
		}
		return run(() => portalApi.login.passwordRenew(newPassword), 'Password not accepted');
	};

	const loadSetup = async () => {
		setup = null;
		setupError = '';
		try {
			const res = await portalApi.login.totpSetup();
			if (expired(res)) return;
			if (!res.success || !res.data) {
				setupError = messageFor(res, 'Setup failed to load');
				return;
			}
			setup = res.data;
		} catch (e) {
			console.error('failed to load the TOTP setup', e);
			setupError = 'Setup failed to load';
		}
	};

	const copy = async (text) => {
		try {
			await navigator.clipboard.writeText(text);
			addToast('Copied', 'Success');
		} catch (e) {
			console.error('failed to copy', e);
			addToast('Failed to copy', 'Error');
		}
	};

	// only a PNG data URL is drawn as the QR code
	const qrSrc = $derived(
		typeof setup?.qr === 'string' && setup.qr.startsWith('data:image/png;base64,') ? setup.qr : ''
	);

	const startOver = async () => {
		step = 'password';
		error = '';
		notice = '';
		password = '';
		focusFirst();
		// the shared host shows the branding of the user's company only
		// during its login steps
		await portalApi.login.cancel();
		if ($portalBranding.sharedHost) {
			loadPortalBranding({ reload: true });
		}
	};

	onMount(async () => {
		const params = $page.url.searchParams;
		const ssoError = params.get('ssoError');
		if (ssoError) {
			error = SSO_ERRORS[ssoError] ?? SSO_ERRORS.failed;
		}
		const wanted = params.get('step');
		if (wanted === 'totp' || wanted === 'totp_setup') {
			await goToStep(wanted);
			return;
		}
		// the page opens at the password step, so a login step left open in this
		// browser is ended first. Else the shared login host would show the
		// branding of that user's company to the next visitor. A full session
		// is kept. This runs before the layout loads the branding, which then
		// shares this load.
		const fresh = loadPortalBranding({ reload: true, before: () => portalApi.login.cancel() });
		// an open session skips the sign in; the store may be stale after a 401
		if ((await loadPortalSession()) === 'signedIn') {
			goto('/dashboard/', { replaceState: true });
			return;
		}
		await fresh;
		focusFirst();
	});

	const inputClass =
		'w-full p-2 rounded-md border-2 border-transparent bg-pc-lightblue text-pc-darkblue dark:bg-gray-800 dark:border-gray-600 dark:text-white focus:outline-none focus:ring-0 focus:border-[color:var(--portal-link)] transition-colors duration-200';
	const labelClass =
		'text-md font-semibold font-titilium text-pc-darkblue dark:text-gray-300 transition-colors duration-200';
	const submitClass =
		'pc-focus w-full p-2 text-xl uppercase rounded-lg font-titilium font-bold transition-opacity duration-200 hover:opacity-90 disabled:opacity-50 disabled:cursor-not-allowed';
	const submitStyle = 'background: var(--portal-accent); color: var(--portal-on-accent);';
	// the outlined button next to the main one, same size and lettering
	const secondaryClass =
		'pc-focus w-full p-2 text-xl uppercase rounded-lg font-titilium font-bold border border-gray-300 dark:border-gray-500 text-slate-700 dark:text-gray-100 hover:bg-gray-100 dark:hover:bg-gray-800 transition-colors duration-200 disabled:opacity-50 disabled:cursor-not-allowed';

	const headings = {
		password: 'Sign in',
		totp: 'Verify',
		totp_setup: 'Set up MFA',
		password_renew: 'New password'
	};
</script>

<PortalHeadTitle title={headings[step]} />
<main
	class="min-h-screen grid grid-cols-1 {sideImage
		? 'lg:grid-cols-2'
		: ''} bg-white dark:bg-gray-900 transition-colors duration-200"
>
	<div class="portal-theme-toggle fixed top-3 right-6 z-50">
		<ThemeToggle />
	</div>
	<div class="flex flex-col min-h-screen">
		{#if loginLogo}
			<div class="px-4 pt-6">
				<PortalBrandingImage
					src={loginLogo}
					alt={`${branding.title} logo`}
					display={slotDisplay(branding, PORTAL_SLOT.loginLogo)}
					boxClass="h-20 w-36 sm:w-48 lg:w-60"
				/>
			</div>
		{/if}
		<div class="flex flex-1 items-center justify-center p-4">
			<div class="w-full max-w-md">
				<p
					class="text-center text-sm font-semibold uppercase tracking-wide text-slate-500 dark:text-gray-400"
				>
					{branding.title}
				</p>
				<h1
					class="mt-2 text-4xl md:text-5xl font-titilium font-bold uppercase text-pc-darkblue dark:text-white text-center transition-colors duration-200"
				>
					{headings[step]}
				</h1>

				<div class="mt-8">
					{#if notice}
						<p role="status" class="mb-4 text-center text-sm text-slate-700 dark:text-gray-200">{notice}</p>
					{/if}
					{#if error}
						<div
							role="alert"
							class="mb-4 rounded-md bg-message-red dark:bg-red-900/60 border-pc-red dark:border-red-700 border text-center px-4 py-3 font-titilium text-gray-900 dark:text-white"
						>
							{error}
						</div>
					{/if}

					{#if step === 'password'}
						{#if !ssoOnlyHere}
							<form onsubmit={onSubmit(submitPassword)} class="flex flex-col gap-4" novalidate>
								<div class="flex flex-col">
									<label for="portal-username" class={labelClass}>Username</label>
									<input
										id="portal-username"
										bind:this={firstField}
										bind:value={username}
										required
										autocomplete="username"
										autocapitalize="none"
										spellcheck="false"
										type="text"
										class={inputClass}
									/>
								</div>
								<div class="flex flex-col">
									<label for="portal-password" class={labelClass}>Password</label>
									<div class="relative flex items-center justify-end">
										{#if isPasswordShown}
											<input
												id="portal-password"
												bind:value={password}
												required
												autocomplete="current-password"
												type="text"
												class="{inputClass} pr-12"
											/>
										{:else}
											<input
												id="portal-password"
												bind:value={password}
												required
												autocomplete="current-password"
												type="password"
												class="{inputClass} pr-12"
											/>
										{/if}
										<button
											type="button"
											class="pc-focus absolute h-8 w-8 mr-2 p-1 rounded hover:opacity-70"
											aria-label={isPasswordShown ? 'Hide password' : 'Show password'}
											aria-pressed={isPasswordShown}
											onclick={() => (isPasswordShown = !isPasswordShown)}
										>
											<img
												src={isPasswordShown ? '/toggle-view.svg' : '/view.svg'}
												alt=""
												class="dark:brightness-0 dark:invert"
											/>
										</button>
									</div>
								</div>
								<button
									type="submit"
									class="{submitClass} mt-4"
									style={submitStyle}
									disabled={isSubmitting || !username || !password}>Sign in</button
								>
							</form>
						{/if}
						{#if discovery}
							{#if !ssoOnlyHere}
								<div class="my-6 flex items-center gap-3 text-sm text-slate-500 dark:text-gray-400">
									<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
									<span>or</span>
									<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
								</div>
							{/if}
							<form onsubmit={onSubmit(submitDiscover)} class="flex flex-col gap-4" novalidate>
								<div class="flex flex-col">
									<span class="flex items-center">
										<label for="portal-sso-email" class={labelClass}>Work email</label>
										<ToolTip>Your email domain picks the single sign on of your organization.</ToolTip>
									</span>
									<input
										id="portal-sso-email"
										bind:value={ssoEmail}
										required
										autocomplete="email"
										autocapitalize="none"
										spellcheck="false"
										type="email"
										class={inputClass}
									/>
								</div>
								{#if discoverError}
									<p role="alert" class="text-sm text-slate-700 dark:text-gray-200">{discoverError}</p>
								{/if}
								{#if discovered?.available}
									<a
										href={discovered.loginURL}
										data-sveltekit-reload
										data-sso-login
										class={ssoOnlyHere
											? `${submitClass} block text-center`
											: `${secondaryClass} block text-center`}
										style={ssoOnlyHere ? submitStyle : ''}>{discovered.label}</a
									>
								{:else}
									{#if discovered}
										<p role="status" class="text-sm text-slate-700 dark:text-gray-200">
											No SSO for this email
										</p>
									{/if}
									<button
										type="submit"
										class="{secondaryClass} block text-center"
										disabled={isDiscovering || !ssoEmail.trim()}>Continue with SSO</button
									>
								{/if}
							</form>
						{:else if sso.enabled}
							{#if sso.ssoOnly}
								<a href={ssoLoginURL} data-sveltekit-reload class="{submitClass} block text-center" style={submitStyle}
									>{sso.label}</a
								>
							{:else}
								<div class="my-6 flex items-center gap-3 text-sm text-slate-500 dark:text-gray-400">
									<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
									<span>or</span>
									<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
								</div>
								<a
									href={ssoLoginURL}
									data-sveltekit-reload
									class="{secondaryClass} block text-center"
									>{sso.label}</a
								>
							{/if}
						{/if}
					{:else if step === 'totp'}
						<div class="flex flex-col gap-4">
							{#if mfaLoadError}
								<div class="text-sm text-slate-700 dark:text-gray-200" role="alert">
									{mfaLoadError}
									<button type="button" class="pc-focus portal-link ml-1 rounded-sm" onclick={loadMFA}
										>Try again</button
									>
								</div>
							{:else if !mfaOptions}
								<p class="text-sm text-slate-500 dark:text-gray-400" role="status">Loading</p>
							{:else}
								{@const showPasskey = mfaOptions.passkey && browserSupportsPasskeys}
								{#if showPasskey}
									<button
										type="button"
										bind:this={firstField}
										data-passkey-login
										class={submitClass}
										style={submitStyle}
										disabled={isSubmitting || isPasskeyRunning}
										onclick={submitPasskey}>Use passkey</button
									>
								{:else if mfaOptions.passkey && !mfaOptions.totp}
									<p class="text-slate-700 dark:text-gray-200">
										This browser can not use passkeys on this page.
									</p>
								{/if}
								{#if mfaOptions.totp}
									{#if showPasskey}
										<div class="my-2 flex items-center gap-3 text-sm text-slate-500 dark:text-gray-400">
											<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
											<span>or</span>
											<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
										</div>
									{/if}
									<form onsubmit={onSubmit(submitTOTP)} class="flex flex-col gap-4" novalidate>
										<div class="flex flex-col">
											<label for="portal-totp" class={labelClass}>Authenticator code</label>
											{#if showPasskey}
												<input
													id="portal-totp"
													bind:value={code}
													required
													inputmode="numeric"
													autocomplete="one-time-code"
													maxlength="8"
													aria-describedby="portal-totp-lost"
													class="{inputClass} tracking-widest"
												/>
											{:else}
												<input
													id="portal-totp"
													bind:this={firstField}
													bind:value={code}
													required
													inputmode="numeric"
													autocomplete="one-time-code"
													maxlength="8"
													aria-describedby="portal-totp-lost"
													class="{inputClass} tracking-widest"
												/>
											{/if}
											<p id="portal-totp-lost" data-totp-lost class="mt-1 text-sm text-slate-500 dark:text-gray-400">
												Lost your authenticator? Contact your administrator
											</p>
										</div>
										<button
											type="submit"
											class={showPasskey ? secondaryClass : `${submitClass} mt-4`}
											style={showPasskey ? '' : submitStyle}
											disabled={isSubmitting || isPasskeyRunning || !code.trim()}>Verify</button
										>
									</form>
								{/if}
								{#if !mfaOptions.totp && !mfaOptions.passkey}
									<p class="text-slate-700 dark:text-gray-200" data-mfa-elsewhere>
										Your passkey is registered on another address. Ask your administrator to reset
										your sign in methods.
									</p>
								{/if}
							{/if}
							<div class="text-sm">
								<button type="button" class="pc-focus portal-link rounded-sm" onclick={startOver}
									>Start over</button
								>
							</div>
						</div>
					{:else if step === 'totp_setup' && setupMethod !== 'app'}
						<div class="flex flex-col gap-4" data-mfa-choice>
							<div>
								<p class="font-semibold text-slate-800 dark:text-gray-100">Passkey (recommended)</p>
								<p class="text-sm text-slate-600 dark:text-gray-300">
									Works with the screen lock of your device or a security key.
								</p>
							</div>
							<button
								type="button"
								bind:this={firstField}
								data-passkey-setup
								class={submitClass}
								style={submitStyle}
								disabled={isSubmitting || isPasskeyRunning}
								onclick={submitPasskey}>Set up passkey</button
							>
							<div class="my-2 flex items-center gap-3 text-sm text-slate-500 dark:text-gray-400">
								<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
								<span>or</span>
								<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
							</div>
							<button
								type="button"
								data-app-setup
								class={secondaryClass}
								disabled={isSubmitting || isPasskeyRunning}
								onclick={chooseApp}>Authenticator app</button
							>
							<div class="text-sm">
								<button type="button" class="pc-focus portal-link rounded-sm" onclick={startOver}
									>Start over</button
								>
							</div>
						</div>
					{:else if step === 'totp_setup'}
						<form onsubmit={onSubmit(submitSetup)} class="flex flex-col gap-4" novalidate>
							<p class="text-slate-700 dark:text-gray-200">Scan the QR code or enter the key in an authenticator app</p>
							{#if setupError}
								<div class="text-sm text-slate-700 dark:text-gray-200" role="alert">
									{setupError}
									<button type="button" class="pc-focus portal-link ml-1 rounded-sm" onclick={loadSetup}
										>Try again</button
									>
								</div>
							{:else if !setup}
								<p class="text-sm text-slate-500 dark:text-gray-400" role="status">Loading</p>
							{:else}
								{#if qrSrc}
									<div class="flex justify-center">
										<img src={qrSrc} alt="Authenticator QR code" class="h-48 w-48 rounded-md bg-white p-2" />
									</div>
								{/if}
								<div class="text-sm">
									<span class="font-semibold text-slate-700 dark:text-gray-200">Key</span>
									<div class="mt-1 flex items-center gap-2">
										<code
											data-totp-key
											class="flex-1 min-w-0 select-all break-all rounded-md bg-pleasant-gray dark:bg-gray-800 px-3 py-2 font-mono text-slate-800 dark:text-gray-100"
											>{setup.secret}</code
										>
										<Button variant="secondary" size="small" title="Copy the key" onclick={() => copy(setup.secret)}
											>Copy</Button
										>
									</div>
								</div>
								<div class="flex flex-col">
									<label for="portal-setup-code" class={labelClass}>Code</label>
									<input
										id="portal-setup-code"
										bind:this={firstField}
										bind:value={code}
										required
										inputmode="numeric"
										autocomplete="one-time-code"
										maxlength="8"
										class="{inputClass} tracking-widest"
									/>
								</div>
								<button
									type="submit"
									class="{submitClass} mt-2"
									style={submitStyle}
									disabled={isSubmitting || !code.trim()}>Verify</button
								>
							{/if}
							<div class="flex flex-wrap gap-x-4 gap-y-2 text-sm">
								{#if browserSupportsPasskeys}
									<button type="button" class="pc-focus portal-link rounded-sm" onclick={chooseMethods}
										>Use a passkey instead</button
									>
								{/if}
								<button type="button" class="pc-focus portal-link rounded-sm" onclick={startOver}
									>Start over</button
								>
							</div>
						</form>
					{:else if step === 'password_renew'}
						<form onsubmit={onSubmit(submitRenew)} class="flex flex-col gap-4" novalidate>
							<p class="text-slate-700 dark:text-gray-200">{MIN_PASSWORD} to {MAX_PASSWORD} characters</p>
							<div class="flex flex-col">
								<label for="portal-new-password" class={labelClass}>New password</label>
								<div class="relative flex items-center justify-end">
									{#if isNewPasswordShown}
										<input
											id="portal-new-password"
											bind:this={firstField}
											bind:value={newPassword}
											required
											minlength={MIN_PASSWORD}
											maxlength={MAX_PASSWORD}
											type="text"
											autocomplete="new-password"
											class="{inputClass} pr-12"
										/>
									{:else}
										<input
											id="portal-new-password"
											bind:this={firstField}
											bind:value={newPassword}
											required
											minlength={MIN_PASSWORD}
											maxlength={MAX_PASSWORD}
											type="password"
											autocomplete="new-password"
											class="{inputClass} pr-12"
										/>
									{/if}
									<button
										type="button"
										class="pc-focus absolute h-8 w-8 mr-2 p-1 rounded hover:opacity-70"
										aria-label={isNewPasswordShown ? 'Hide password' : 'Show password'}
										aria-pressed={isNewPasswordShown}
										onclick={() => (isNewPasswordShown = !isNewPasswordShown)}
									>
										<img
											src={isNewPasswordShown ? '/toggle-view.svg' : '/view.svg'}
											alt=""
											class="dark:brightness-0 dark:invert"
										/>
									</button>
								</div>
							</div>
							<div class="flex flex-col">
								<label for="portal-new-password-repeat" class={labelClass}>Repeat new password</label>
								<div class="relative flex items-center justify-end">
									{#if isRepeatPasswordShown}
										<input
											id="portal-new-password-repeat"
											bind:value={newPasswordRepeat}
											required
											type="text"
											autocomplete="new-password"
											class="{inputClass} pr-12"
										/>
									{:else}
										<input
											id="portal-new-password-repeat"
											bind:value={newPasswordRepeat}
											required
											type="password"
											autocomplete="new-password"
											class="{inputClass} pr-12"
										/>
									{/if}
									<button
										type="button"
										class="pc-focus absolute h-8 w-8 mr-2 p-1 rounded hover:opacity-70"
										aria-label={isRepeatPasswordShown ? 'Hide password' : 'Show password'}
										aria-pressed={isRepeatPasswordShown}
										onclick={() => (isRepeatPasswordShown = !isRepeatPasswordShown)}
									>
										<img
											src={isRepeatPasswordShown ? '/toggle-view.svg' : '/view.svg'}
											alt=""
											class="dark:brightness-0 dark:invert"
										/>
									</button>
								</div>
							</div>
							<button
								type="submit"
								class="{submitClass} mt-4"
								style={submitStyle}
								disabled={isSubmitting || !newPassword || !newPasswordRepeat}>Save password</button
							>
							<div class="text-sm">
								<button type="button" class="pc-focus portal-link rounded-sm" onclick={startOver}
									>Start over</button
								>
							</div>
						</form>
					{/if}
				</div>
			</div>
		</div>
	</div>
	{#if sideImage}
		<!-- a picture next to the form, decorative -->
		<div class="hidden lg:block h-full">
			<PortalBrandingImage
				src={sideImage}
				alt=""
				display={slotDisplay(branding, PORTAL_SLOT.loginSideImage)}
				boxClass="w-full h-full"
			/>
		</div>
	{/if}
</main>
