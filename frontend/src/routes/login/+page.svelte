<script>
	import { goto } from '$app/navigation';
	import Input from '../../lib/components/Input.svelte';
	import { AppStateService } from '$lib/service/appState';
	import { onMount } from 'svelte';
	import { UserService } from '$lib/service/user';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import { hideIsLoading, showIsLoading } from '$lib/store/loading';
	import { api } from '$lib/api/apiProxy';
	import { addToast } from '$lib/store/toast';
	import { page } from '$app/stores';
	import ThemeToggle from '$lib/components/ThemeToggle.svelte';
	import { setupTheme, setupOSThemeListener, theme } from '$lib/theme.js';
	import {
		branding,
		loadBranding,
		brandingImageURL,
		brandingDisplayFor,
		BRANDING_SLOT,
		BRANDING_DEFAULTS
	} from '$lib/store/branding';
	import BrandingImage from '$lib/components/BrandingImage.svelte';
	import Note from '$lib/components/Note.svelte';
	import { getPasskey } from '$lib/utils/webauthn.js';

	// branding resolves the login logo and side image, falling back to the
	// bundled defaults when no custom image is uploaded
	const loginLogoSrc = $derived(
		$branding.loginLogo === 'custom'
			? brandingImageURL(BRANDING_SLOT.loginLogo, $branding.version)
			: $theme === 'dark'
				? BRANDING_DEFAULTS.loginLogoDark
				: BRANDING_DEFAULTS.loginLogoLight
	);
	const loginLogoDisplay = $derived(brandingDisplayFor($branding, BRANDING_SLOT.loginLogo));
	// only collapse to the centered layout once branding has loaded, so the
	// two column layout does not shift while the state is still unknown
	const sideImageRemoved = $derived($branding.loaded && $branding.loginSideImageHidden);
	const sideImageSrc = $derived(
		$branding.loginSideImage === 'custom'
			? brandingImageURL(BRANDING_SLOT.loginSideImage, $branding.version)
			: BRANDING_DEFAULTS.loginSideImage
	);
	const sideImageDisplay = $derived(brandingDisplayFor($branding, BRANDING_SLOT.loginSideImage));

	// services
	const appState = AppStateService.instance;
	const userService = UserService.instance;

	// local state
	let formValues = $state({
		username: '',
		password: '',
		mfaTOTP: ''
	});
	let mfaRecoveryFormValues = $state({
		recoveryCode: ''
	});
	let isMFARecoveryModalVisible = $state(false);
	let isMFAModalVisible = $state(false);
	let loginError = $state('');
	let mfaError = $state('');
	let mfaRecoveryLoginError = $state('');
	let isPasswordShown = $state(false);
	const inputType = $derived(isPasswordShown ? 'text' : 'password');
	let isSSOEnabled = $state(false);
	let ssoProviderType = $state('entra');
	let exclusiveLogin = $state(false);

	let isSubmitting = $state(false);

	// the second factors the server offers after the password
	let mfa = $state.raw({ totp: true, passkey: false, passkeyHosts: [] });
	// the passkey challenge to answer, used once
	let passkeyChallenge = $state.raw(null);
	let passkeyError = $state('');
	let isPasskeyRunning = $state(false);

	// the server takes about one login call a second, so the calls of the
	// passkey step wait for the gap after the call before them
	let lastLoginAt = 0;
	const paceLogin = async () => {
		const wait = lastLoginAt + 1100 - Date.now();
		if (wait > 0) {
			await new Promise((resolve) => setTimeout(resolve, wait));
		}
		lastLoginAt = Date.now();
	};

	const setMFA = (data) => {
		lastLoginAt = Date.now();
		const challenge = data?.passkey?.ceremony && data?.passkey?.options ? data.passkey : null;
		mfa = {
			totp: data?.totp !== false,
			passkey: !!challenge,
			passkeyHosts: Array.isArray(data?.passkeyHosts) ? data.passkeyHosts : []
		};
		passkeyChallenge = challenge;
	};

	// a passkey challenge is used once, so a new one is fetched with the
	// password after each failed try
	const refreshPasskeyChallenge = async () => {
		passkeyChallenge = null;
		try {
			await paceLogin();
			const res = await userService.login(formValues.username, formValues.password);
			if (res.statusCode === 200 && res.data?.mfa && res.data?.passkey) {
				passkeyChallenge = res.data.passkey;
				return true;
			}
		} catch (e) {
			console.error('failed to get a new passkey challenge', e);
		}
		return false;
	};

	const onClickPasskey = async () => {
		if (isPasskeyRunning) {
			return;
		}
		passkeyError = '';
		isPasskeyRunning = true;
		try {
			if (!passkeyChallenge && !(await refreshPasskeyChallenge())) {
				passkeyError = 'Passkey sign in is not available, try again';
				return;
			}
			const challenge = passkeyChallenge;
			passkeyChallenge = null;
			let credential;
			try {
				credential = await getPasskey(challenge.options);
			} catch (e) {
				passkeyError = e?.message || 'Passkey request failed';
				refreshPasskeyChallenge();
				return;
			}
			showIsLoading();
			await paceLogin();
			const res = await userService.loginPasskey(
				formValues.username,
				formValues.password,
				challenge.ceremony,
				credential
			);
			if (res.statusCode === 200 && !res.data?.mfa) {
				return;
			}
			if (res.statusCode === 429) {
				passkeyError = 'Too many attempts, try again in a few minutes';
			} else if (res.statusCode === 400 && res.error) {
				passkeyError = res.error;
			} else if (res.statusCode === 401) {
				passkeyError = 'Invalid credentials';
			} else {
				passkeyError = 'Unknown error';
			}
			refreshPasskeyChallenge();
		} catch (e) {
			console.error('passkey login failed', e);
			passkeyError = 'Unknown error';
			refreshPasskeyChallenge();
		} finally {
			isPasskeyRunning = false;
			hideIsLoading();
		}
	};

	// hooks
	onMount(() => {
		// initialize theme system
		setupTheme();
		setupOSThemeListener();
		// load branding so a custom logo and side image show before login
		loadBranding();

		// if the user is already logged in, we want to redirect to the dashboard
		if (appState.isLoggedIn()) {
			console.info('login: navigating to /dashboard');
			goto('/dashboard/');
			return;
		}
		refreshIsSSOEnabled();
		if ($page.url.searchParams.get('ssoAuthError')) {
			addToast(ssoErrorMessage($page.url.searchParams.get('reason')), 'Error');
		}
	});

	// maps the reason code from the SSO callback to a message shown to the user
	const ssoErrorMessage = (reason) => {
		switch (reason) {
			case 'not_provisioned':
				return 'SSO login failed: this account does not exist in Phishing Club. An administrator must create it first.';
			case 'email_not_verified':
				return 'SSO login failed: your email is not verified by the identity provider.';
			case 'no_email':
				return 'SSO login failed: the identity provider did not return an email address.';
			case 'mfa_required':
				return 'SSO login failed: multi factor authentication is required by the configured authentication context.';
			default:
				return 'SSO login failed';
		}
	};

	const refreshIsSSOEnabled = async () => {
		showIsLoading();
		try {
			const res = await api.sso.isEnabled();
			if (res.data && res.data.enabled) {
				isSSOEnabled = true;
				ssoProviderType = res.data.providerType || 'entra';
				exclusiveLogin = !!res.data.exclusiveLogin;
			}
		} catch (e) {
			addToast('failed to check sso status', 'Error');
			console.error('failed to check sso status', e);
		} finally {
			hideIsLoading();
		}
	};

	/**
	 * Submit the MFA recovery code
	 * @param {'password'|'totp'|'recovery'} method
	 * @param {Event} event  the submit event
	 */
	const onSubmitLogin = async (method, event) => {
		if (event) {
			event.preventDefault?.();
		}
		isSubmitting = true;
		showIsLoading();
		try {
			let res;
			switch (method) {
				case 'password': {
					res = await userService.login(formValues.username, formValues.password);
					break;
				}
				case 'totp': {
					res = await userService.login(
						formValues.username,
						formValues.password,
						formValues.mfaTOTP
					);
					break;
				}
				case 'recovery': {
					res = await userService.login(
						formValues.username,
						formValues.password,
						'',
						mfaRecoveryFormValues.recoveryCode
					);
					break;
				}
			}
			switch (res.statusCode) {
				case 200: {
					loginError = '';
					if (res.data.mfa) {
						if (method === 'password') {
							setMFA(res.data);
							passkeyError = '';
						}
						isMFAModalVisible = true;
						return;
					}
					if (method === 'recovery') {
						alert('WARNING: MFA IS NOW DISABLED');
						return;
					}
					break;
				}
				case 400: {
					// if a mfa token was supplied then the error is for MFA
					if (formValues.mfaTOTP) {
						mfaError = 'Invalid MFA code';
						break;
					}
					if (method === 'recovery') {
						mfaRecoveryLoginError = 'Invalid recovery code';
						break;
					}
					loginError = 'Invalid credentials';
				}
				case 401: {
					loginError = 'Invalid credentials';
					break;
				}
				case 429: {
					// the limit on wrong codes of an account answers with a
					// message and lasts minutes, the limit per address has none
					const wait =
						typeof res.error === 'string' && res.error.includes('minutes')
							? 'a few minutes'
							: 'a few seconds';
					if (method === 'recovery') {
						mfaRecoveryLoginError = `Too many attempts - try again in ${wait}`;
						break;
					}
					if (formValues.mfaTOTP) {
						mfaError = `Too many attempts - try again in ${wait}`;
						break;
					}
					loginError = 'Too many attempts - try again in a few seconds';
					// if a mfa token was supplied then the error is for MFA
					break;
				}
				default: {
					if (method === 'recovery') {
						mfaRecoveryLoginError = 'Unknown error';
						break;
					}
					if (formValues.mfaTOTP) {
						mfaError = 'Unknown error';
						break;
					}
					loginError = 'Unknown error';
					break;
				}
			}
		} catch (e) {
			console.error(e);
		} finally {
			isSubmitting = false;
			hideIsLoading();
		}
		return false;
	};
	const showMFARecoveryModal = () => {
		isMFARecoveryModalVisible = true;
	};

	const handleClick = (e) => {
		e.preventDefault();
		isPasswordShown = !isPasswordShown;
	};

	const closeMFAModal = () => {
		isMFAModalVisible = false;
		formValues.mfaTOTP = '';
		mfaError = '';
		passkeyError = '';
	};

	const closeMFARecoveryModal = () => {
		isMFARecoveryModalVisible = false;
		mfaRecoveryFormValues.recoveryCode = '';
		mfaRecoveryLoginError = '';
	};

	const openMFARecoveryModal = () => {
		closeMFAModal();
		isMFARecoveryModalVisible = true;
	};
</script>

<HeadTitle title="Sign in" />
<main
	class="h-screen grid grid-cols-1 {sideImageRemoved
		? ''
		: 'lg:grid-cols-2 xl:grid-cols-2 2xl:grid-cols-2'} bg-white dark:bg-gray-900 transition-colors duration-200"
>
	<!-- theme toggle -->
	<div class="fixed top-3 right-6 z-50">
		<ThemeToggle />
	</div>

	<div class="flex items-center justify-center h-full">
		<BrandingImage
			src={loginLogoSrc}
			alt="phishing club logo"
			display={loginLogoDisplay}
			ready={$branding.loaded}
			boxClass="fixed top-6 left-4 z-40 h-24 w-36 sm:w-48 lg:w-60"
		/>
		<div
			class="flex flex-col items-center justify-center p-4 w-full sm:w-full md:w-3/4 lg:w-2/3 xl:w-2/3 2xl:w-2/3 {sideImageRemoved
				? 'lg:max-w-xl'
				: ''}"
		>
			<div class="flex flex-col items-center justify-center w-full p-4">
				<h1
					class="text-4xl md:text-5xl lg:text-5xl xl:text-5xl 2xl:text-5xl font-titilium font-bold uppercase text-pc-darkblue dark:text-white text-center transition-colors duration-200"
				>
					Please sign in
				</h1>
			</div>

			<div class="flex flex-col items-center justify-center w-full p-px md:p-px lg:p-4">
				{#if loginError}
					<div
						role="alert"
						class="mx-4 w-[calc(100%-2rem)] rounded-md bg-message-red dark:bg-red-900/60 border-pc-red dark:border-red-700 border text-center px-4 py-3 font-titilium text-gray-900 dark:text-white transition-colors duration-200"
					>
						{loginError}
					</div>
				{/if}

				<form
					id="login-form"
					onsubmit={(e) => onSubmitLogin('password', e)}
					class="flex flex-col items-center justify-center w-full md:p-px lg:p-4"
				>
					{#if !exclusiveLogin}
					<div class="flex flex-col w-full p-4 h-24">
						<label
							for="Username"
							class="text-md font-semibold font-titilium text-pc-darkblue dark:text-gray-300 transition-colors duration-200"
							>Username</label
						>
						<input
							required
							onkeyup={(event) => {
								const t = /** @type {HTMLInputElement} */ (event.target);
								formValues.username = t.value;
							}}
							onkeydown={(event) => {
								if (event.key === 'Enter') {
									onSubmitLogin('password', null);
								}
							}}
							value={formValues.username}
							autocomplete="off"
							tabindex="0"
							type="text"
							id="Username"
							name="Username"
							class="w-full p-2 rounded-md border-2 border-transparent bg-pc-lightblue text-pc-darkblue dark:bg-gray-800 dark:border-gray-600 dark:text-white focus:outline-none focus:ring-0 focus:border-cta-blue dark:focus:border-highlight-blue transition-colors duration-200"
						/>
					</div>
					<div class="flex flex-col w-full p-4 h-24">
						<label
							for="Password"
							class="text-md font-semibold font-titilium text-pc-darkblue dark:text-gray-300 transition-colors duration-200"
							>Password</label
						>
						<div class="relative flex items-center justify-end">
							<button
								type="button"
								class="pc-focus absolute h-8 w-8 z-10 mr-2 p-1 rounded hover:opacity-70"
								aria-label={isPasswordShown ? 'Hide password' : 'Show password'}
								aria-pressed={isPasswordShown}
								onclick={handleClick}
							>
								{#if isPasswordShown}
									<img
										src="/toggle-view.svg"
										alt=""
										class="dark:filter dark:brightness-0 dark:invert transition-all duration-200"
									/>
								{:else}
									<img
										src="/view.svg"
										alt=""
										class="dark:filter dark:brightness-0 dark:invert transition-all duration-200"
									/>
								{/if}
							</button>
							<input
								required
								onkeyup={(event) => {
									const t = /** @type {HTMLInputElement} */ (event.target);
									formValues.password = t.value;
								}}
								onkeydown={(event) => {
									if (event.key === 'Enter') {
										onSubmitLogin('password', null);
									}
								}}
								value={formValues.password}
								autocomplete="off"
								tabindex="0"
								type={inputType}
								id="Password"
								name="Password"
								class="relative w-full p-2 pr-12 rounded-md border-2 border-transparent bg-pc-lightblue text-pc-darkblue dark:bg-gray-800 dark:border-gray-600 dark:text-white focus:outline-none focus:ring-0 focus:border-cta-blue dark:focus:border-highlight-blue transition-colors duration-200"
							/>
						</div>
					</div>
					{/if}
					{#if !exclusiveLogin}
						<div class="flex flex-col items-center justify-center w-full p-4 mt-8 h-16">
							<button
								type="submit"
								disabled={isSubmitting}
								class="pc-focus w-full p-2 text-white text-2xl bg-cta-blue hover:bg-active-blue dark:hover:bg-highlight-blue rounded-lg font-phudu font-bold transition-colors duration-200 disabled:opacity-50 dark:disabled:opacity-60 disabled:cursor-not-allowed"
								>Login</button
							>
						</div>
					{/if}
					{#if isSSOEnabled}
						<div class="flex justify-center w-full p-4 {exclusiveLogin ? 'mt-8' : 'mt-2'}">
							<a
								href={ssoProviderType === 'oidc'
									? '/api/v1/sso/oidc/login'
									: '/api/v1/sso/entra-id/login'}
								class="font-titilium font-semibold text-cta-blue dark:text-highlight-blue hover:underline transition-colors duration-200"
							>
								Sign in with SSO
							</a>
						</div>
					{/if}
				</form>
				<Modal headerText={'Multifactor check'} visible={isMFAModalVisible} onClose={closeMFAModal}>
					<FormGrid
						onsubmit={(e) => {
							onSubmitLogin('totp', e);
						}}
					>
						<FormColumns>
							<FormColumn>
								{#if mfa.passkey}
									<p
										class="text-center text-lg text-gray-900 dark:text-white transition-colors duration-200"
									>
										Sign in with your passkey
									</p>
									<div class="flex justify-center py-2">
										<FormButton type="button" isSubmitting={isPasskeyRunning} onclick={onClickPasskey}
											>Use passkey</FormButton
										>
									</div>
									<FormError message={passkeyError} />
								{/if}
								{#if mfa.passkeyHosts.length}
									<Note boxed>
										Your passkeys are registered for: {mfa.passkeyHosts.join(', ')}. Open the admin on
										one of those addresses.
									</Note>
								{/if}
								{#if mfa.totp}
									{#if mfa.passkey}
										<div
											class="my-2 flex items-center gap-3 text-sm text-gray-500 dark:text-gray-400"
										>
											<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
											<span>or</span>
											<span class="h-px flex-1 bg-gray-200 dark:bg-gray-700"></span>
										</div>
									{/if}
									<p
										class="text-center text-lg text-gray-900 dark:text-white transition-colors duration-200"
									>
										Enter the MFA code from your authenticator app
									</p>
									<Input fieldName={'MFA Code'} type="text" bind:value={formValues.mfaTOTP} />

									<div class="flex flex-col">
										<p
											class="text-sm text-gray-700 dark:text-gray-300 transition-colors duration-200"
										>
											No access to your authenticator app? Use a recovery code <button
												type="button"
												onclick={showMFARecoveryModal}
												class="pc-focus rounded-sm text-cta-blue dark:text-highlight-blue hover:underline"
												>here</button
											>
										</p>
									</div>
								{/if}
							</FormColumn>
						</FormColumns>
						{#if mfa.totp}
							<FormError message={mfaError} />
							<div
								class="row-start-7 py-4 row-span-2 col-start-1 col-span-3 border-t-2 dark:border-gray-600 w-full flex flex-row justify-center items-center sm:justify-center md:justify-center lg:justify-end xl:justify-end 2xl:justify-end transition-colors duration-200"
							>
								<FormButton>Verify</FormButton>
							</div>
						{/if}
					</FormGrid>
				</Modal>
				<Modal
					headerText={'MFA Recovery'}
					visible={isMFARecoveryModalVisible}
					onClose={closeMFARecoveryModal}
				>
					<FormGrid
						onsubmit={(e) => {
							onSubmitLogin('recovery', e);
						}}
					>
						<FormColumns>
							<FormColumn>
								<div class="sm:px-8 py-4">
									<p
										class="text-center text-lg text-gray-900 dark:text-white transition-colors duration-200"
									>
										Enter one of your MFA recovery codes
									</p>
									<Input
										fieldName={'MFA Recovery Code'}
										type="text"
										bind:value={mfaRecoveryFormValues.recoveryCode}
									/>
								</div>
							</FormColumn>
						</FormColumns>

						<FormError message={mfaRecoveryLoginError} />
						<div
							class="row-start-7 py-4 row-span-2 col-start-1 col-span-3 border-t-2 dark:border-gray-600 w-full flex flex-row justify-center items-center sm:justify-center md:justify-center lg:justify-end xl:justify-end 2xl:justify-end transition-colors duration-200"
						>
							<FormButton>Verify</FormButton>
						</div>
					</FormGrid>
				</Modal>
			</div>
		</div>
	</div>
	{#if !sideImageRemoved}
		<div class="hidden lg:block h-full">
			<BrandingImage
				src={sideImageSrc}
				alt="login side image"
				display={sideImageDisplay}
				ready={$branding.loaded}
				boxClass="w-full h-full"
			/>
		</div>
	{/if}
</main>
