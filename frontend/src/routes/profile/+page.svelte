<script>
	import { api } from '$lib/api/apiProxy.js';
	import { goto } from '$app/navigation';
	import { onMount } from 'svelte';
	import { UserService } from '$lib/service/user';
	import FormButton from '$lib/components/FormButton.svelte';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Form from '$lib/components/Form.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import PasswordField from '$lib/components/PasswordField.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import Button from '$lib/components/Button.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import Headline from '$lib/components/Headline.svelte';
	import { hideIsLoading, showIsLoading } from '$lib/store/loading';
	import Alert from '$lib/components/Alert.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import { onClickCopy } from '$lib/utils/common';
	import Note from '$lib/components/Note.svelte';
	import RelativeTime from '$lib/components/RelativeTime.svelte';
	import { createPasskey, passkeySupported } from '$lib/utils/webauthn.js';

	// same footer row as SettingsCard so profile and settings buttons line up
	const footerClass = 'mt-auto pt-6 flex justify-end';
	const noteClass =
		'bg-gray-50 dark:bg-gray-900/40 p-4 rounded-md text-sm text-gray-600 dark:text-gray-300';

	// services
	const userService = UserService.instance;

	// bindings
	const changeNameFormValues = $state({
		fullname: null
	});

	const changeUsernameFormValues = $state({
		username: null
	});

	const changePasswordFormValues = $state({
		currentPassword: null,
		newPassword: null,
		repeatNewPassword: null
	});

	let apiKey = $state('');
	let apiKeyTemp = $state('');

	// local state
	let isInitiallyLoaded = $state(false);
	let isAPIModalVisible = $state(false);
	let isNewAPIKeyModalVisible = $state(false);
	let isDeleteAPIKeyModalVisible = $state(false);
	let isMFASetupModalVisible = $state(false);
	let isDisableMFAModalVisible = $state(false);
	let isMFAEnabled = $state(false);
	let mfaSetupVerified = $state(false);

	let changeNameError = $state('');
	let changeUsernameError = $state('');
	let changePasswordError = $state('');
	let mfaSetupError = $state('');
	let mfaVerifyError = $state('');
	let mfaDisableError = $state('');
	let apiKeyError = $state('');

	let mfaSetupFormValues = $state({
		password: '',
		verificationCode: ''
	});
	let mfaDisableFormValues = $state({
		totpToken: ''
	});
	let mfaValues = $state({
		totpCode: '',
		totpURL: '',
		totpRecoveryCode: ''
	});

	let hasPassword = $state(false);

	// passkeys
	let passkeys = $state.raw([]);
	let passkeyHost = $state('');
	// false when the admin is opened on an IP address
	let passkeyHostSupported = $state(true);
	const browserSupportsPasskeys = passkeySupported();
	let isAddPasskeyModalVisible = $state(false);
	let isRemovePasskeyModalVisible = $state(false);
	let isPasskeySubmitting = $state(false);
	let passkeyAddError = $state('');
	let passkeyRemoveError = $state('');
	let passkeyRemoveTarget = $state.raw(null);
	let addPasskeyFormValues = $state({ password: '', name: '' });
	let removePasskeyFormValues = $state({ password: '' });

	// component logic
	const resetMFAValues = () => {
		mfaSetupFormValues.password = '';
		mfaSetupFormValues.verificationCode = '';
		mfaValues.totpCode = '';
		mfaValues.totpURL = '';
		mfaValues.toptRecoveryCode = '';
		mfaDisableFormValues.totpToken = '';
	};

	// hooks
	onMount(async () => {
		showIsLoading();
		await refreshUser();
		await refreshIsMFAEnabled();
		await refreshPasskeys();
		await refreshMaskeAPIKey();
		hideIsLoading();
		isInitiallyLoaded = true;
	});

	// component logic
	const refreshUser = async () => {
		try {
			// ping to get the latest user info from the session details
			const res = await api.session.ping();
			if (!res.success) {
				throw res.error;
			}
			const res2 = await api.user.getByID(res.data.userID);
			if (!res.success) {
				throw res.error;
			}
			changeUsernameFormValues.username = res2.data.username;
			changeNameFormValues.fullname = res2.data.name;
			hasPassword = !!res2.data.hasPassword;
			return;
		} catch (e) {
			addToast('Failed to load user', 'Error');
			console.error('failed to load user', e);
		}
	};

	const onClickChangeUsername = async () => {
		changeUsernameError = '';
		try {
			const res = await userService.changeUsername(changeUsernameFormValues.username);
			if (!res.success) {
				changeUsernameError = res.error;
				throw res.error;
			}
			changeUsernameError = '';
		} catch (e) {
			console.error('failed to change username', e);
			return false;
		}
		return true;
	};

	const onClickChangeFullname = async () => {
		changeNameError = '';
		try {
			const res = await userService.changeFullname(changeNameFormValues.fullname);
			if (!res.success) {
				changeNameError = res.error;
				throw res.error;
			}
			changeNameError = '';
		} catch (e) {
			console.error('failed to change name', e);
			return false;
		}
		return true;
	};

	const onClickChangePassword = async () => {
		changePasswordError = '';
		// check if the new password and repeated password match
		if (changePasswordFormValues.newPassword !== changePasswordFormValues.repeatNewPassword) {
			changePasswordError = 'Current and repeated password do not match.';
			return;
		}
		try {
			const res = await api.user.changePassword(
				changePasswordFormValues.currentPassword,
				changePasswordFormValues.newPassword
			);
			if (!res.success) {
				changePasswordError = res.error;
				return;
			}
			addToast('Password changed - login required', 'Success');
			userService.clear();
			console.info('profile: changed password - navigating to login');
			goto('/login/');
		} catch (e) {
			addToast('Failed to change password', 'Error');
			console.error('failed to change password', e);
		}
	};

	const closeMFASetupModal = () => {
		isMFASetupModalVisible = false;
		mfaSetupVerified = false;
		resetMFAValues();
	};

	const refreshIsMFAEnabled = async () => {
		try {
			const res = await api.user.isTOTPMFAEnabled();
			if (!res.success) {
				throw res.error;
			}
			isMFAEnabled = res.data.enabled;
			return;
		} catch (err) {
			console.error('failed to load MFA status', err);
			addToast('Failed to load MFA status', 'Error');
		}
	};

	const onClickSetupTOTPMFA = async () => {
		mfaSetupError = '';
		try {
			const res = await api.user.setupTOTPMFA(mfaSetupFormValues.password);
			if (!res.success) {
				mfaSetupError = res.error;
				return;
			}
			isMFASetupModalVisible = true;
			mfaValues.totpCode = res.data.base32;
			mfaValues.totpURL = res.data.url;
			mfaValues.totpRecoveryCode = res.data.recoveryCode;

			const qrRes = await api.utils.qrTOTP(res.data.url);
			if (!qrRes.success) {
				throw new Error('failed to get QR code');
			}
			const imageBlob = URL.createObjectURL(qrRes.data);
			const img = document.getElementById('totp-qr-code');
			if (!(img instanceof HTMLImageElement)) {
				throw new Error('failed to get img element');
			}
			// the image holds its own copy once loaded
			img.onload = () => URL.revokeObjectURL(imageBlob);
			img.src = imageBlob;
		} catch (e) {
			addToast('Failed to setup OTP MFA', 'Error');
			console.error('failed to setup OTP MFA', e);
		}
	};

	const refreshMaskeAPIKey = async () => {
		try {
			// ping to get the latest user info from the session details
			const res = await api.user.getAPIKeyMasked();
			if (!res.success) {
				throw res.error;
			}
			apiKey = res.data.apiKey;
			return;
		} catch (e) {
			addToast('Failed to get API key', 'Error');
			console.error('failed to get API key', e);
		}
	};

	const onClickCreateAPIKey = async () => {
		apiKeyError = '';
		// if no api key exists, create it and show the copy alert
		if (!apiKey.length) {
			try {
				await createAPIKey();
				isAPIModalVisible = true;
			} catch (e) {}
		} else {
			// if a key already exist, it will be overwritten, show a warning
			isNewAPIKeyModalVisible = true;
		}
	};

	const createAPIKey = async () => {
		try {
			const res = await api.user.upsertAPIKey();
			if (!res.success) {
				apiKeyError = res.error;
				return false;
			}
			apiKeyTemp = res.data.apiKey;
			addToast('Created API key', 'Success');
		} catch (e) {
			addToast('Failed to create API key', 'Error');
			console.error('failed to create API key', e);
			throw e;
		}
	};

	const openShowRemoveAPIKeyModal = (e) => {
		e.preventDefault();
		isDeleteAPIKeyModalVisible = true;
	};

	const closeShowRemoveAPIKeyModal = () => {
		isDeleteAPIKeyModalVisible = false;
	};

	const removeAPIKey = async () => {
		apiKeyError = '';
		try {
			const res = await api.user.removeAPIKey();
			if (!res.success) {
				apiKeyError = res.error;
				return;
			}
			apiKey = '';
			addToast('Removed API key', 'Success');
		} catch (e) {
			addToast('Failed to remove API key', 'Error');
			console.error('failed to remove API key', e);
		}
	};

	const onClickVerifyTOTPMFA = async () => {
		mfaVerifyError = '';
		try {
			const res = await api.user.setupVerifyTOTPMFA(mfaSetupFormValues.verificationCode);
			if (!res.success) {
				mfaVerifyError = res.error;
				return;
			}
			addToast('MFA setup complete', 'Success');
			isMFAEnabled = true;
			mfaSetupVerified = true;
			mfaValues.totpCode = '';
			mfaValues.totpURL = '';
			refreshIsMFAEnabled();
		} catch (e) {
			addToast('Failed to verify OTP MFA', 'Error');
			console.error('failed to verify OTP MFA', e);
		}
	};

	const onClickDisableMFA = async () => {
		mfaDisableError = '';
		try {
			const res = await api.user.disableTOTPMFA(mfaDisableFormValues.totpToken);
			if (!res.success) {
				mfaDisableError = res.error;
				return;
			}
			addToast('MFA has been disabled', 'Success');
			closeDisableMFAModal();
			isMFAEnabled = false;
			refreshIsMFAEnabled();
		} catch (e) {
			addToast('Failed to disable MFA', 'Error');
			console.error('failed to disable MFA', e);
		}
	};

	const closeDisableMFAModal = () => {
		isDisableMFAModalVisible = false;
		resetMFAValues();
	};

	const refreshPasskeys = async () => {
		try {
			const res = await api.user.getPasskeys();
			if (!res.success) {
				throw res.error;
			}
			passkeys = res.data?.passkeys ?? [];
			passkeyHost = res.data?.host ?? '';
			passkeyHostSupported = res.data?.supported !== false;
		} catch (err) {
			console.error('failed to load passkeys', err);
			addToast('Failed to load passkeys', 'Error');
		}
	};

	const formatDate = (value) => {
		if (!value) {
			return '';
		}
		const d = new Date(value);
		return Number.isNaN(d.getTime()) ? '' : d.toLocaleDateString();
	};

	const openAddPasskeyModal = () => {
		addPasskeyFormValues.password = '';
		addPasskeyFormValues.name = '';
		passkeyAddError = '';
		isAddPasskeyModalVisible = true;
	};

	const closeAddPasskeyModal = () => {
		isAddPasskeyModalVisible = false;
		addPasskeyFormValues.password = '';
		addPasskeyFormValues.name = '';
		passkeyAddError = '';
	};

	// a rate limited response has no body, so res.error is not readable
	const passkeyErrorMessage = (res) =>
		res.statusCode === 429 ? 'Too many attempts, try again in a moment' : res.error;

	const onSubmitAddPasskey = async () => {
		passkeyAddError = '';
		isPasskeySubmitting = true;
		try {
			const begin = await api.user.registerPasskey(addPasskeyFormValues.password);
			if (!begin.success) {
				passkeyAddError = passkeyErrorMessage(begin);
				return;
			}
			let credential;
			try {
				credential = await createPasskey(begin.data.options);
			} catch (e) {
				passkeyAddError = e?.message || 'Passkey request failed';
				return;
			}
			const res = await api.user.registerPasskeyVerify(
				begin.data.ceremony,
				addPasskeyFormValues.name.trim(),
				credential
			);
			if (!res.success) {
				passkeyAddError = passkeyErrorMessage(res);
				return;
			}
			addToast('Passkey added', 'Success');
			closeAddPasskeyModal();
			refreshPasskeys();
		} catch (e) {
			addToast('Failed to add passkey', 'Error');
			console.error('failed to add passkey', e);
		} finally {
			isPasskeySubmitting = false;
		}
	};

	const openRemovePasskeyModal = (passkey) => {
		passkeyRemoveTarget = passkey;
		removePasskeyFormValues.password = '';
		passkeyRemoveError = '';
		isRemovePasskeyModalVisible = true;
	};

	const closeRemovePasskeyModal = () => {
		isRemovePasskeyModalVisible = false;
		passkeyRemoveTarget = null;
		removePasskeyFormValues.password = '';
		passkeyRemoveError = '';
	};

	const onSubmitRemovePasskey = async () => {
		if (!passkeyRemoveTarget) {
			return;
		}
		passkeyRemoveError = '';
		isPasskeySubmitting = true;
		try {
			const res = await api.user.removePasskey(
				passkeyRemoveTarget.id,
				removePasskeyFormValues.password
			);
			if (!res.success) {
				passkeyRemoveError = passkeyErrorMessage(res);
				return;
			}
			addToast('Passkey removed', 'Success');
			closeRemovePasskeyModal();
			refreshPasskeys();
		} catch (e) {
			addToast('Failed to remove passkey', 'Error');
			console.error('failed to remove passkey', e);
		} finally {
			isPasskeySubmitting = false;
		}
	};
</script>

<HeadTitle title="Profile" />
<main class="pb-8">
	<Headline docSlug="settings">Profile</Headline>
	{#if isInitiallyLoaded}
		<div class="max-w-7xl pt-4 space-y-8">
			<!-- Profile and Password Section -->
			<div class="flex flex-wrap gap-6">
				<SettingsCard title="Account Details" description="Your username and display name.">
					<Form
						fullHeight
						fullWidth
						onsubmit={async () => {
							const res = await Promise.all([onClickChangeUsername(), onClickChangeFullname()]);
							if (res.some((r) => !r)) {
								addToast('Failed to update profile', 'Error');
								return;
							}
							addToast('Profile updated', 'Success');
						}}
					>
						<div>
							<TextField
								required
								minLength={1}
								maxLength={64}
								width="full"
								pattern="[a-zA-Z0-9]+"
								bind:value={changeUsernameFormValues.username}>Username</TextField
							>
							<TextField
								required
								minLength={1}
								maxLength={64}
								width="full"
								bind:value={changeNameFormValues.fullname}>Name</TextField
							>
							<FormError message={changeUsernameError} />
							<FormError message={changeNameError} />
						</div>
						<div class={footerClass}>
							<FormButton size={'large'}>Save Changes</FormButton>
						</div>
					</Form>
				</SettingsCard>

				<SettingsCard
					title="Password Settings"
					description={hasPassword ? 'Change the password you sign in with.' : ''}
				>
					{#if hasPassword}
						<Form fullHeight fullWidth onsubmit={onClickChangePassword}>
							<div>
								<PasswordField
									required
									minLength={16}
									maxLength={64}
									width="full"
									bind:value={changePasswordFormValues.currentPassword}
									>Current password</PasswordField
								>
								<PasswordField
									required
									minLength={16}
									maxLength={64}
									width="full"
									bind:value={changePasswordFormValues.newPassword}>New password</PasswordField
								>
								<PasswordField
									minLength={16}
									maxLength={64}
									required
									width="full"
									bind:value={changePasswordFormValues.repeatNewPassword}
									>Repeat new password</PasswordField
								>
								<FormError message={changePasswordError} />
							</div>
							<div class={footerClass}>
								<FormButton size={'large'}>Update Password</FormButton>
							</div>
						</Form>
					{:else}
						<p class={noteClass}>This account has no password set and signs in via SSO.</p>
					{/if}
				</SettingsCard>

				<SettingsCard
					title="Multi-Factor Authentication"
					description={!hasPassword
						? ''
						: isMFAEnabled
							? passkeys.length
								? 'Sign in asks for a passkey or a code from your authenticator app.'
								: 'Sign in asks for a code from your authenticator app.'
							: passkeys.length
								? 'Sign in asks for a passkey. You can also set up an authenticator app.'
								: 'Confirm your password to set up an authenticator app.'}
				>
					{#if hasPassword}
						{#if isMFAEnabled}
							<div class="text-sm flex items-center gap-2 mt-2">
								<span class="text-gray-500 dark:text-gray-400">Status</span>
								<StatusBadge tone="success">Enabled</StatusBadge>
							</div>
							<div class={footerClass}>
								<Button
									size={'large'}
									type="button"
									variant="danger-outline"
									onclick={() => {
										isDisableMFAModalVisible = true;
									}}>Disable authenticator app</Button
								>
							</div>
						{:else}
							<Form onsubmit={onClickSetupTOTPMFA} fullHeight fullWidth>
								<div>
									<div class="text-sm flex items-center gap-2 mt-2 mb-2">
										<span class="text-gray-500 dark:text-gray-400">Status</span>
										{#if passkeys.length}
											<StatusBadge tone="success">Enabled</StatusBadge>
										{:else}
											<StatusBadge tone="warning">Not enabled</StatusBadge>
										{/if}
									</div>
									<PasswordField
										required
										minLength={16}
										maxLength={64}
										width="full"
										bind:value={mfaSetupFormValues.password}>Password</PasswordField
									>
									<FormError message={mfaSetupError} />
								</div>
								<div class={footerClass}>
									<FormButton size={'large'}>Set up authenticator app</FormButton>
								</div>
							</Form>
						{/if}
					{:else}
						<p class={noteClass}>MFA is managed through your SSO provider.</p>
					{/if}
				</SettingsCard>

				<SettingsCard
					title="Passkeys"
					description={hasPassword
						? 'Sign in with your device screen lock or a security key instead of a code.'
						: ''}
				>
					{#if hasPassword}
						{#if passkeys.length}
							<ul class="divide-y divide-gray-200 dark:divide-gray-700 text-sm" data-passkeys>
								{#each passkeys as passkey (passkey.id)}
									<li class="flex items-start justify-between gap-4 py-3">
										<div class="min-w-0">
											<p
												class="font-semibold text-gray-700 dark:text-gray-100 break-words"
												title={passkey.name}
											>
												{passkey.name}
											</p>
											<p class="text-gray-500 dark:text-gray-400 break-all">
												Registered for {passkey.rpId}
											</p>
											<p class="text-gray-500 dark:text-gray-400">
												Added {formatDate(passkey.createdAt)}, last used
												{#if passkey.lastUsedAt}
													<RelativeTime value={passkey.lastUsedAt} />
												{:else}
													never
												{/if}
											</p>
										</div>
										<button
											type="button"
											class="pc-focus shrink-0 rounded-sm text-sm font-semibold uppercase text-red-700 dark:text-red-400 hover:underline"
											onclick={() => openRemovePasskeyModal(passkey)}>Remove</button
										>
									</li>
								{/each}
							</ul>
						{:else}
							<p class={noteClass}>No passkeys added.</p>
						{/if}
						{#if !passkeyHostSupported}
							<Note boxed class="mt-4">
								Passkeys need the admin to be opened on a domain name with a dot, such as
								admin.example.com. {passkeyHost} can not hold a passkey.
							</Note>
						{:else if !browserSupportsPasskeys}
							<Note boxed class="mt-4">This browser can not use passkeys on this page.</Note>
						{:else}
							<div class={footerClass}>
								<Button size={'large'} type="button" onclick={openAddPasskeyModal}
									>Add passkey</Button
								>
							</div>
						{/if}
					{:else}
						<p class={noteClass}>MFA is managed through your SSO provider.</p>
					{/if}
				</SettingsCard>

				<SettingsCard title="API Access">
					<Form fullHeight fullWidth onsubmit={onClickCreateAPIKey}>
						{#if !!apiKey.length}
							<div>
								<TextField readonly width="full" bind:value={apiKey}>
									Access key {apiKey.length ? '(masked)' : ''}
								</TextField>
								<FormError message={apiKeyError} />
							</div>
							<div class={footerClass}>
								<Button
									size={'large'}
									variant="danger-outline"
									type="button"
									onclick={openShowRemoveAPIKeyModal}>Delete Key</Button
								>
							</div>
						{:else}
							<p class="mb-3 text-sm text-gray-600 dark:text-gray-300">
								An API key lets scripts and integrations call the API with your permissions.
							</p>
							<p class={noteClass}>No API key exists.</p>
							<div class={footerClass}>
								<FormButton size={'large'}>Create API Key</FormButton>
							</div>
						{/if}
					</Form>
				</SettingsCard>
			</div>
		</div>
		<!-- Modals -->
		<Modal
			bind:visible={isDisableMFAModalVisible}
			headerText="Disable authenticator app"
			onClose={closeDisableMFAModal}
		>
			<FormGrid onsubmit={onClickDisableMFA}>
				<FormColumns>
					<FormColumn>
						<div class="space-y-4 w-full">
							<div class="bg-gray-50 dark:bg-gray-700 p-4 rounded-md">
								<p class="text-sm text-gray-700 dark:text-gray-300">
									{passkeys.length
										? 'Sign in will ask for a passkey only.'
										: 'Disabling it will reduce the security of your account.'} Please confirm this
									action by entering a verification code.
								</p>
							</div>

							<TextField
								required
								bind:value={mfaDisableFormValues.totpToken}
								placeholder="Enter 6-digit code"
							>
								Verification Code
							</TextField>
							<FormError message={mfaDisableError} />
						</div>
					</FormColumn>
				</FormColumns>
				<FormFooter closeModal={closeDisableMFAModal} okText="Disable" />
			</FormGrid>
		</Modal>
		<Modal
			bind:visible={isAddPasskeyModalVisible}
			headerText="Add passkey"
			onClose={closeAddPasskeyModal}
			isSubmitting={isPasskeySubmitting}
		>
			<FormGrid onsubmit={onSubmitAddPasskey} isSubmitting={isPasskeySubmitting}>
				<FormColumns>
					<FormColumn>
						<div class="space-y-4 w-full">
							<p class="text-sm text-gray-700 dark:text-gray-300">
								Confirm your password. Your browser then asks you to create the passkey.
							</p>
							<PasswordField
								required
								minLength={16}
								maxLength={64}
								width="full"
								bind:value={addPasskeyFormValues.password}>Password</PasswordField
							>
							<TextField
								optional
								maxLength={64}
								width="full"
								placeholder="e.g. Work laptop"
								bind:value={addPasskeyFormValues.name}>Name</TextField
							>
							<FormError message={passkeyAddError} />
						</div>
					</FormColumn>
				</FormColumns>
				<FormFooter
					closeModal={closeAddPasskeyModal}
					isSubmitting={isPasskeySubmitting}
					okText="Add passkey"
				/>
			</FormGrid>
		</Modal>

		<Modal
			bind:visible={isRemovePasskeyModalVisible}
			headerText="Remove passkey"
			onClose={closeRemovePasskeyModal}
			isSubmitting={isPasskeySubmitting}
		>
			<FormGrid onsubmit={onSubmitRemovePasskey} isSubmitting={isPasskeySubmitting}>
				<FormColumns>
					<FormColumn>
						<div class="space-y-4 w-full">
							<p class="text-sm text-gray-700 dark:text-gray-300">
								Removes <span class="font-semibold">{passkeyRemoveTarget?.name}</span>. Confirm with
								your password.
							</p>
							<PasswordField
								required
								minLength={16}
								maxLength={64}
								width="full"
								bind:value={removePasskeyFormValues.password}>Password</PasswordField
							>
							<FormError message={passkeyRemoveError} />
						</div>
					</FormColumn>
				</FormColumns>
				<FormFooter
					closeModal={closeRemovePasskeyModal}
					isSubmitting={isPasskeySubmitting}
					okText="Remove"
				/>
			</FormGrid>
		</Modal>

		<!--
		bind:visible={isMFASetupModalVisible}
		-->

		<Modal
			headerText="Setup Multi-Factor Authentication"
			bind:visible={isMFASetupModalVisible}
			onClose={closeMFASetupModal}
		>
			{#if !mfaSetupVerified}
				<FormGrid onsubmit={onClickVerifyTOTPMFA}>
					<FormColumns>
						<FormColumn>
							<!-- Step 1 -->
							<div class="space-y-6 w-full">
								<div>
									<h3 class="text-xl font-semibold text-gray-700 dark:text-white mb-2">
										1. Scan QR Code
									</h3>
									<p class="text-gray-600 dark:text-gray-300 mb-4">
										Use your authenticator app (like Google Authenticator or Authy) to scan the QR
										code below.
									</p>
									<div class="flex justify-center bg-gray-50 dark:bg-gray-700 p-6 rounded-lg">
										<img class="max-w-[200px]" id="totp-qr-code" alt="QR code for MFA TOTP setup" />
									</div>
								</div>

								<!-- Alternative Method -->
								<div class="border-gray-200 dark:border-gray-600 pt-4">
									<h3 class="text-lg font-medium text-gray-700 dark:text-gray-200 mb-2">
										Can't scan the QR code?
									</h3>
									<p class="text-gray-600 dark:text-gray-300 mb-2">
										Enter this code manually in your authenticator app:
									</p>
									<button
										type="button"
										onclick={(e) => {
											e.preventDefault();
											onClickCopy(mfaValues.totpCode);
										}}
										class="pc-focus flex items-center bg-gray-100 hover:bg-gray-200 dark:bg-gray-700 dark:hover:bg-gray-600 py-2 px-4 rounded-md text-gray-700 dark:text-gray-100 transition-colors"
									>
										<span class="totp-code font-mono">{mfaValues.totpCode}</span>
										<img class="ml-2 w-4 h-4 invert dark:invert-0" src="/icon-copy.svg" alt="copy code" />
									</button>
								</div>

								<!-- Step 2 -->
								<div class="border-t border-gray-200 dark:border-gray-600 pt-4">
									<h3 class="text-xl font-semibold text-gray-700 dark:text-gray-200 mb-2">
										2. Verify Setup
									</h3>
									<p class="text-gray-600 dark:text-gray-300 mb-4">
										Enter the 6-digit code from your authenticator app:
									</p>
									<TextField
										required
										bind:value={mfaSetupFormValues.verificationCode}
										placeholder="Enter 6-digit code"
									/>
									<FormError message={mfaVerifyError} />
								</div>
							</div>
						</FormColumn>
					</FormColumns>
					<FormFooter closeModal={closeMFASetupModal} okText="Verify and Enable" />
				</FormGrid>
			{:else}
				<FormGrid onsubmit={closeMFASetupModal}>
					<FormColumns>
						<FormColumn>
							<div class="space-y-6 w-full">
								<p class="font-semibold text-gray-700 dark:text-white">MFA is now enabled.</p>

								<div>
									<h3 class="text-xl font-semibold text-gray-700 dark:text-white mb-2">
										Save Your Recovery Code
									</h3>
									<p class="text-gray-600 dark:text-gray-300 mb-4">
										Store this recovery code in a safe place. You'll need it if you lose access to
										your authenticator app:
									</p>
									<button
										onclick={(e) => {
											e.preventDefault();
											onClickCopy(mfaValues.totpRecoveryCode);
										}}
										class="pc-focus flex items-center bg-gray-100 hover:bg-gray-200 dark:bg-gray-700 dark:hover:bg-gray-600 py-3 px-4 rounded-md text-gray-700 dark:text-gray-100 w-full mb-4 transition-colors"
									>
										<span class="totp-recoveryCode font-mono">{mfaValues.totpRecoveryCode}</span>
										<img class="ml-2 w-4 h-4 invert dark:invert-0" src="/icon-copy.svg" alt="copy code" />
									</button>

									<div class="bg-gray-50 dark:bg-gray-700 p-4 rounded-md mb-6">
										<p class="font-semibold text-gray-900 dark:text-white mb-2">Important:</p>
										<p class="text-sm text-gray-700 dark:text-gray-300">
											Without this recovery code, you may lose access to your account if you lose
											your authenticator device.
										</p>
									</div>
								</div>
							</div>
						</FormColumn>
					</FormColumns>
					<FormFooter closeModal={closeMFASetupModal} okText="Done" closeText="Close" />
				</FormGrid>
			{/if}
		</Modal>
	{/if}
	<Alert
		headline={'Remove API key'}
		onConfirm={async () => {
			await removeAPIKey();
			isDeleteAPIKeyModalVisible = true;
			closeShowRemoveAPIKeyModal();
			return { success: true };
		}}
		ok="OK"
		bind:visible={isDeleteAPIKeyModalVisible}
	>
		<SubHeadline>
			<span>Please confirm you want to remove the API key.</span>
		</SubHeadline>
	</Alert>
	<Alert
		headline={'New API Key'}
		onConfirm={async () => {
			await createAPIKey();
			await refreshMaskeAPIKey();
			isNewAPIKeyModalVisible = false;
			isAPIModalVisible = true;
			return { success: true };
		}}
		ok="OK"
		bind:visible={isNewAPIKeyModalVisible}
	>
		<SubHeadline>
			<span>Creating a new API key will deactivate the old one.</span>
		</SubHeadline>
	</Alert>
	<Alert
		headline={'API Key'}
		onConfirm={async () => {
			await refreshMaskeAPIKey();
			apiKeyTemp = '';
			isAPIModalVisible = false;
			return { success: true };
		}}
		ok="OK"
		noCancel={true}
		bind:visible={isAPIModalVisible}
	>
		<SubHeadline>
			<span class="font-bold">Copy this key and keep it safe.</span>
			<br /><br />After closing this dialog it will no longer be possible to see the API key again</SubHeadline
		>
		<TextField
			onclick={(e) => {
				e.preventDefault();
				navigator.clipboard.writeText(apiKeyTemp);
				addToast('API key is copied to clipboard', 'Info');
			}}
			readonly
			value={apiKeyTemp}
			width="full">Click to copy</TextField
		>
	</Alert>
</main>
