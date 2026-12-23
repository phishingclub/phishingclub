<script>
	import { tick, untrack } from 'svelte';
	import { addToast } from '$lib/store/toast';
	import Modal from '../Modal.svelte';
	import Alert from '../Alert.svelte';
	import TextField from '../TextField.svelte';
	import TextareaField from '../TextareaField.svelte';
	import SelectSquare from '../SelectSquare.svelte';
	import FormSection from '../form/FormSection.svelte';
	import FormError from '../FormError.svelte';
	import FormGrid from '../FormGrid.svelte';
	import FormFooter from '../FormFooter.svelte';
	import Button from '../Button.svelte';
	import Note from '../Note.svelte';
	import StatusBadge from '../StatusBadge.svelte';
	import FieldLabel from '../form/FieldLabel.svelte';
	import { api } from '$lib/api/apiProxy.js';

	/** @type {{ visible?: boolean, company?: { id: string, name: string } | null, usesSharedHost?: boolean, onchange?: () => void }} */
	let {
		visible = $bindable(),
		company = null,
		// the company signs in on the shared login host, where the email domain
		// picks the company
		usesSharedHost = false,
		onchange = () => {}
	} = $props();
	if (visible === undefined) visible = false;

	const DEFAULT_SCOPES = 'openid email profile';
	const DEFAULT_LABEL = 'Sign in with SSO';

	let config = $state.raw(null);
	let callbackURL = $state('');
	let form = $state(emptyForm());
	let isLoading = $state(false);
	let isSaving = $state(false);
	let isTesting = $state(false);
	let isDeleting = $state(false);
	let isDeleteAlertVisible = $state(false);
	let formError = $state('');
	let formErrorEl = $state.raw();
	let testResult = $state.raw(null);

	function emptyForm() {
		return {
			enabled: false,
			preset: 'oidc',
			issuerURL: '',
			tenantID: '',
			clientID: '',
			clientSecret: '',
			clearClientSecret: false,
			scopes: '',
			acrValues: '',
			buttonLabel: '',
			ssoOnly: false,
			ssoRequireTOTP: false,
			// one email domain per line
			emailDomains: ''
		};
	}

	const reset = () => {
		config = null;
		callbackURL = '';
		form = emptyForm();
		formError = '';
		testResult = null;
		isDeleteAlertVisible = false;
	};

	const fill = (sso) => {
		form = sso
			? {
					enabled: !!sso.enabled,
					preset: sso.preset || 'oidc',
					issuerURL: sso.preset === 'entra' ? '' : sso.issuerURL || '',
					tenantID: sso.tenantID || '',
					clientID: sso.clientID || '',
					clientSecret: '',
					clearClientSecret: false,
					scopes: sso.scopes || '',
					acrValues: sso.acrValues || '',
					buttonLabel: sso.buttonLabel || '',
					ssoOnly: !!sso.ssoOnly,
					ssoRequireTOTP: !!sso.ssoRequireTOTP,
					emailDomains: (sso.emailDomains ?? []).join('\n')
				}
			: emptyForm();
	};

	const load = async () => {
		isLoading = true;
		formError = '';
		try {
			const res = await api.portal.sso.get(company.id);
			if (!res?.success) {
				formError = res?.error ?? 'Failed to load the SSO settings';
				return;
			}
			config = res.data?.sso ?? null;
			callbackURL = res.data?.callbackURL ?? '';
			fill(config);
		} catch (e) {
			console.error('failed to load portal sso', e);
			formError = 'Failed to load the SSO settings';
		} finally {
			isLoading = false;
		}
	};

	// a blank secret keeps the stored one only while the provider, issuer or
	// tenant and client id stay the same
	const keepsSecret = $derived(
		!!config?.hasClientSecret &&
			form.preset === config?.preset &&
			(form.preset === 'entra'
				? form.tenantID.trim().toLowerCase() === (config?.tenantID ?? '')
				: form.issuerURL.trim() === (config?.issuerURL ?? '')) &&
			form.clientID.trim() === (config?.clientID ?? '')
	);
	const secretPlaceholder = $derived(
		keepsSecret && !form.clearClientSecret ? 'Stored, leave empty to keep' : ''
	);
	const isEntra = $derived(form.preset === 'entra');

	const onSave = async () => {
		formError = '';
		testResult = null;
		isSaving = true;
		try {
			const res = await api.portal.sso.upsert(company.id, {
				...form,
				issuerURL: isEntra ? '' : form.issuerURL.trim(),
				tenantID: isEntra ? form.tenantID.trim() : '',
				clientID: form.clientID.trim(),
				emailDomains: form.emailDomains
					.split(/[\s,]+/)
					.map((d) => d.trim().toLowerCase())
					.filter(Boolean)
			});
			if (!res?.success) {
				formError = res?.error ?? 'Failed to save the SSO settings';
				// the error sits below the fields, out of view in a long form
				await tick();
				formErrorEl?.scrollIntoView({ block: 'center', behavior: 'smooth' });
				return;
			}
			addToast('SSO settings saved', 'Success');
			onchange?.();
			visible = false;
		} catch (e) {
			console.error('failed to save portal sso', e);
			addToast('Failed to save the SSO settings', 'Error');
		} finally {
			isSaving = false;
		}
	};

	const onTest = async () => {
		testResult = null;
		isTesting = true;
		try {
			const res = await api.portal.sso.test(company.id);
			if (!res?.success) {
				testResult = { ok: false, error: res?.error ?? 'Test failed' };
				return;
			}
			testResult = res.data;
		} catch (e) {
			console.error('failed to test portal sso', e);
			testResult = { ok: false, error: 'Test failed' };
		} finally {
			isTesting = false;
		}
	};

	const onConfirmDelete = async () => {
		isDeleting = true;
		try {
			const res = await api.portal.sso.delete(company.id);
			if (!res?.success) {
				return { success: false, error: res?.error ?? 'Failed to delete the SSO settings' };
			}
			addToast('SSO settings deleted', 'Success');
			onchange?.();
			visible = false;
			return { success: true };
		} finally {
			isDeleting = false;
		}
	};

	const copy = async (text) => {
		try {
			await navigator.clipboard.writeText(text);
			addToast('Copied', 'Success');
		} catch (e) {
			console.error('failed to copy', e);
		}
	};

	const onOff = [
		{ label: 'On', value: true },
		{ label: 'Off', value: false }
	];
	const yesNo = [
		{ label: 'Yes', value: true },
		{ label: 'No', value: false }
	];
	const presets = [
		{ label: 'OpenID Connect', value: 'oidc' },
		{ label: 'Entra ID', value: 'entra' }
	];

	const isBusy = $derived(isSaving || isTesting || isDeleting);

	$effect.pre(() => {
		if (visible && company) untrack(() => load());
	});

	$effect.pre(() => {
		if (!visible) untrack(() => reset());
	});

	// a typed secret replaces the stored one, so removing it is moot
	$effect.pre(() => {
		if (form.clientSecret && form.clearClientSecret) form.clearClientSecret = false;
	});

	$effect.pre(() => {
		if (!form.enabled && form.ssoOnly) form.ssoOnly = false;
	});
</script>

<Modal headerText="Portal SSO" bind:visible isSubmitting={isBusy}>
	{#if isLoading}
		<div class="w-[640px] max-w-full flex items-center justify-center py-10">
			<p class="text-gray-500 dark:text-gray-400">Loading...</p>
		</div>
	{:else}
	<!-- the server checks the fields, so SSO off saves with empty ones -->
	<FormGrid onsubmit={onSave} isSubmitting={isBusy} novalidate>
		<div class="w-[640px] max-w-full py-4 sm:p-6 space-y-6">
			<FormSection title="Connection">
				<SelectSquare
					label="SSO"
					toolTipText="SSO creates no accounts. A portal user is linked by verified email at the first SSO sign in."
					options={onOff}
					disabled={isBusy}
					bind:value={form.enabled}
				/>
				<SelectSquare label="Provider" options={presets} disabled={isBusy} bind:value={form.preset} />
				{#if isEntra}
					<TextField
						id="portal-sso-tenant"
						width="full"
						required
						disabled={isBusy}
						placeholder="00000000-0000-0000-0000-000000000000"
						toolTipText="The directory (tenant) ID; common and other multi tenant values are refused. Add the optional claim xms_edov to the ID token, else no email counts as verified."
						bind:value={form.tenantID}>Tenant ID</TextField
					>
				{:else}
					<TextField
						id="portal-sso-issuer"
						width="full"
						required
						type="url"
						disabled={isBusy}
						placeholder="https://idp.example.com"
						bind:value={form.issuerURL}>Issuer URL</TextField
					>
				{/if}
				<TextField
					id="portal-sso-client-id"
					width="full"
					required
					maxLength={255}
					disabled={isBusy}
					bind:value={form.clientID}>Client ID</TextField
				>
				<TextField
					id="portal-sso-client-secret"
					type="password"
					width="full"
					optional
					disabled={isBusy}
					placeholder={secretPlaceholder}
					toolTipText="PKCE is always used, a public client needs no secret."
					bind:value={form.clientSecret}>Client secret</TextField
				>
				{#if config?.hasClientSecret}
					<p class="text-xs text-gray-500 dark:text-gray-400" id="portal-sso-secret-state">
						{#if form.clearClientSecret}
							Removed on save.
							<button
								type="button"
								class="pc-focus rounded-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
								onclick={() => (form.clearClientSecret = false)}>Keep it</button
							>
						{:else}
							{keepsSecret
								? 'A secret is stored. Empty keeps it.'
								: 'A secret is stored. Enter it again or it is removed on save.'}
							{#if !form.clientSecret}
								<button
									type="button"
									id="portal-sso-clear-secret"
									class="pc-focus rounded-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
									onclick={() => (form.clearClientSecret = true)}>Remove stored secret</button
								>
							{/if}
						{/if}
					</p>
				{/if}
				<TextField
					id="portal-sso-scopes"
					width="full"
					optional
					disabled={isBusy}
					placeholder={DEFAULT_SCOPES}
					bind:value={form.scopes}>Scopes</TextField
				>
				<TextField
					id="portal-sso-acr"
					width="full"
					optional
					disabled={isBusy}
					toolTipText="Asks the provider for an authentication context such as MFA. A token without it is refused."
					bind:value={form.acrValues}>ACR values</TextField
				>
				<TextareaField
					id="portal-sso-email-domains"
					fullWidth
					required={usesSharedHost}
					optional={!usesSharedHost}
					placeholder="contoso.com"
					toolTipText="One per line, at most 50. Needed for SSO on the shared login host: the email domain picks the company. A domain belongs to one company."
					bind:value={form.emailDomains}>Email domains</TextareaField
				>
				{#if usesSharedHost && form.enabled && !form.emailDomains.trim()}
					<Note class="mb-2" id="portal-sso-email-domains-note">Needed on the shared login host.</Note>
				{/if}
				<TextField
					id="portal-sso-label"
					width="full"
					optional
					maxLength={40}
					disabled={isBusy}
					placeholder={DEFAULT_LABEL}
					bind:value={form.buttonLabel}>Button label</TextField
				>
				<div class="py-2">
					<label for="portal-sso-callback" class="flex"
						><FieldLabel toolTipText="Register this redirect URL at the provider."
							>Callback URL</FieldLabel
						></label
					>
					{#if callbackURL}
						<div class="flex items-start gap-2">
							<output
								id="portal-sso-callback"
								aria-label="Callback URL"
								class="block flex-1 min-w-0 px-3 py-2 text-sm rounded-md bg-grayblue-light dark:bg-gray-900/60 border border-transparent dark:border-gray-700/60 text-slate-700 dark:text-gray-300 font-mono break-all select-all transition-colors duration-200"
								>{callbackURL}</output
							>
							<Button type="button" variant="secondary" size="small" onclick={() => copy(callbackURL)}
								>Copy</Button
							>
						</div>
					{:else}
						<Note>Pick a login host first.</Note>
					{/if}
				</div>
			</FormSection>

			<FormSection title="Sign in">
				<SelectSquare
					label="SSO only?"
					toolTipText="Refuses password sign in for every portal user of this company. If the provider fails, turn SSO only or SSO off here, then use Unlink SSO or Reset password on the user."
					options={yesNo}
					disabled={isBusy || !form.enabled}
					bind:value={form.ssoOnly}
				/>
				{#if !form.enabled}
					<Note class="mb-2">Needs SSO on.</Note>
				{/if}
				<SelectSquare
					label="MFA after SSO?"
					toolTipText="Asks for a portal passkey or authenticator code after the provider sign in."
					options={yesNo}
					disabled={isBusy}
					bind:value={form.ssoRequireTOTP}
				/>
			</FormSection>

			{#if config}
				<div class="space-y-2">
					<FieldLabel toolTipText="Runs discovery against the saved settings. Saving with SSO on runs it too."
						>Test</FieldLabel
					>
					<Button type="button" variant="secondary" size="medium" disabled={isBusy} onclick={onTest}
						>{isTesting ? 'Testing...' : 'Test'}</Button
					>
					{#if testResult}
						<div class="text-sm space-y-1" role="status" id="portal-sso-test-result">
							<StatusBadge tone={testResult.ok ? 'success' : 'danger'}
								>{testResult.ok ? 'Test passed' : 'Test failed'}</StatusBadge
							>
							{#if testResult.ok && testResult.issuer}
								<p class="text-gray-600 dark:text-gray-300 break-all">Issuer {testResult.issuer}</p>
							{/if}
							{#if !testResult.ok && testResult.error}
								<p class="text-gray-600 dark:text-gray-300 break-words">{testResult.error}</p>
							{/if}
						</div>
					{/if}
				</div>
			{/if}

			<div bind:this={formErrorEl}><FormError message={formError} /></div>
		</div>
		<FormFooter closeModal={() => (visible = false)} isSubmitting={isSaving} disabled={isBusy}>
			{#if config}
				<span class="mr-auto"
					><Button
						type="button"
						size="medium"
						variant="danger-outline"
						disabled={isBusy}
						onclick={() => (isDeleteAlertVisible = true)}>Delete</Button
					></span
				>
			{/if}
		</FormFooter>
	</FormGrid>
	{/if}
</Modal>

<Alert
	headline="Delete portal SSO"
	bind:visible={isDeleteAlertVisible}
	onConfirm={onConfirmDelete}
	verification="delete"
>
	<p>
		Delete the SSO settings of <strong>{company?.name}</strong>? Every SSO link of its portal users is
		removed and their portal sessions end.
	</p>
</Alert>
