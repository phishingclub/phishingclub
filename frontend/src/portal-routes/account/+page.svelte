<script>
	import { parseUserAgent } from '$lib/utils/userAgent.js';
	import { onMount, onDestroy } from 'svelte';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import PasswordField from '$lib/components/PasswordField.svelte';
	import Button from '$lib/components/Button.svelte';
	import Note from '$lib/components/Note.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
	import { formatShortDateTime, formatDate, pageQuery, ACCENT_BUTTON } from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';
	import TextField from '$lib/components/TextField.svelte';
	import Modal from '$lib/components/portal/PortalModal.svelte';
	import { createPasskey, passkeySupported } from '$lib/utils/webauthn.js';

	const MIN_PASSWORD = 15;
	const MAX_PASSWORD = 65;

	const user = $derived($portalSession.user || {});

	let currentPassword = $state('');
	let newPassword = $state('');
	let repeatPassword = $state('');
	let passwordError = $state('');
	let passwordSaved = $state(false);
	let isSaving = $state(false);

	const changePassword = async () => {
		passwordError = '';
		passwordSaved = false;
		if (newPassword.length < MIN_PASSWORD || newPassword.length > MAX_PASSWORD) {
			passwordError = `Use ${MIN_PASSWORD} to ${MAX_PASSWORD} characters`;
			return;
		}
		if (newPassword !== repeatPassword) {
			passwordError = 'Passwords do not match';
			return;
		}
		isSaving = true;
		try {
			const res = await portalApi.account.changePassword(currentPassword, newPassword);
			if (!res.success) {
				if (res.statusCode === 429)
					passwordError =
						res.error && res.error !== 'invalid JSON in response'
							? res.error
							: 'Too many attempts, try again later';
				else if (res.statusCode !== 401) passwordError = res.error || 'Password not changed';
				return;
			}
			currentPassword = '';
			newPassword = '';
			repeatPassword = '';
			passwordSaved = true;
			// the other sessions are signed out by the change
			refreshSessions();
		} finally {
			isSaving = false;
		}
	};

	const sessionParams = newTableURLParams({ sortBy: 'last seen', sortOrder: 'desc' });
	const sessionSort = { 'signed in': 'created_at', 'last seen': 'last_seen_at' };
	let sessions = $state.raw([]);
	let sessionsNext = $state(false);
	let sessionsLoading = $state(false);
	let revoking = $state('');

	const refreshSessions = async () => {
		sessionsLoading = true;
		try {
			const res = await portalApi.account.sessions(pageQuery(sessionParams, sessionSort));
			if (res.success) {
				sessions = res.data?.rows ?? [];
				sessionsNext = !!res.data?.hasNextPage;
			} else if (res.statusCode !== 401) {
				addToast('Failed to load the sessions', 'Error');
			}
		} finally {
			sessionsLoading = false;
		}
	};

	const revoke = async (session) => {
		revoking = session.id;
		try {
			const res = await portalApi.account.revokeSession(session.id);
			if (!res.success) {
				if (res.statusCode !== 401) addToast('Session not revoked', 'Error');
				return;
			}
			addToast('Session revoked', 'Success');
			refreshSessions();
		} finally {
			revoking = '';
		}
	};

	// passkeys, managed only in a password session
	const browserSupportsPasskeys = passkeySupported();
	let passkeys = $state.raw([]);
	let canManagePasskeys = $state(false);
	let isPasskeyBusy = $state(false);
	let isAddPasskeyVisible = $state(false);
	let addPasskeyPassword = $state('');
	let addPasskeyName = $state('');
	let addPasskeyError = $state('');
	let isRemovePasskeyVisible = $state(false);
	let removePasskeyTarget = $state.raw(null);
	let removePasskeyPassword = $state('');
	let removePasskeyError = $state('');

	const serverMessage = (res, fallback) => {
		if (res.error && res.error !== 'invalid JSON in response') return res.error;
		if (res.statusCode === 429) return 'Too many attempts, try again later';
		return fallback;
	};

	const refreshPasskeys = async () => {
		const res = await portalApi.account.passkeys();
		if (res.success) {
			passkeys = res.data?.passkeys ?? [];
			canManagePasskeys = res.data?.canManage === true;
		} else if (res.statusCode !== 401) {
			addToast('Failed to load the passkeys', 'Error');
		}
	};

	const openAddPasskey = () => {
		addPasskeyPassword = '';
		addPasskeyName = '';
		addPasskeyError = '';
		isAddPasskeyVisible = true;
	};
	const closeAddPasskey = () => {
		isAddPasskeyVisible = false;
		addPasskeyPassword = '';
		addPasskeyName = '';
		addPasskeyError = '';
	};

	const addPasskey = async () => {
		if (isPasskeyBusy || !addPasskeyPassword) return;
		addPasskeyError = '';
		isPasskeyBusy = true;
		try {
			const begin = await portalApi.account.passkeyBegin(addPasskeyPassword);
			if (!begin.success) {
				if (begin.statusCode !== 401) addPasskeyError = serverMessage(begin, 'Passkey not added');
				return;
			}
			let credential;
			try {
				credential = await createPasskey(begin.data.options);
			} catch (e) {
				addPasskeyError = e?.message || 'Passkey request failed';
				return;
			}
			const res = await portalApi.account.addPasskey(
				begin.data.ceremony,
				addPasskeyName.trim(),
				credential
			);
			if (!res.success) {
				if (res.statusCode !== 401) addPasskeyError = serverMessage(res, 'Passkey not added');
				return;
			}
			addToast('Passkey added', 'Success');
			closeAddPasskey();
			refreshPasskeys();
		} finally {
			isPasskeyBusy = false;
		}
	};

	const openRemovePasskey = (passkey) => {
		removePasskeyTarget = passkey;
		removePasskeyPassword = '';
		removePasskeyError = '';
		isRemovePasskeyVisible = true;
	};
	const closeRemovePasskey = () => {
		isRemovePasskeyVisible = false;
		removePasskeyTarget = null;
		removePasskeyPassword = '';
		removePasskeyError = '';
	};

	const removePasskey = async () => {
		if (isPasskeyBusy || !removePasskeyTarget || !removePasskeyPassword) return;
		removePasskeyError = '';
		isPasskeyBusy = true;
		try {
			const res = await portalApi.account.removePasskey(removePasskeyTarget.id, removePasskeyPassword);
			if (!res.success) {
				if (res.statusCode !== 401) removePasskeyError = serverMessage(res, 'Passkey not removed');
				return;
			}
			addToast('Passkey removed', 'Success');
			closeRemovePasskey();
			refreshPasskeys();
		} finally {
			isPasskeyBusy = false;
		}
	};

	onMount(() => {
		sessionParams.onChange(refreshSessions);
		refreshSessions();
		refreshPasskeys();
	});
	onDestroy(() => sessionParams.unsubscribe());
</script>

<PortalHeadTitle title="Account" />
<main>
	<Headline>Account</Headline>

	<div class="mt-4 flex flex-wrap gap-6">
		<SettingsCard title="Profile">
			<dl class="space-y-2 text-sm">
				<div>
					<dt class="text-slate-500 dark:text-gray-400">Name</dt>
					<dd class="text-slate-800 dark:text-gray-100 break-words">{user.name || '-'}</dd>
				</div>
				<div>
					<dt class="text-slate-500 dark:text-gray-400">Username</dt>
					<dd class="text-slate-800 dark:text-gray-100 break-words">{user.username || '-'}</dd>
				</div>
				<div>
					<dt class="text-slate-500 dark:text-gray-400">Email</dt>
					<dd class="text-slate-800 dark:text-gray-100 break-words">{user.email || '-'}</dd>
				</div>
				<div>
					<dt class="text-slate-500 dark:text-gray-400">Signed in with</dt>
					<dd class="text-slate-800 dark:text-gray-100">{user.authMethod === 'sso' ? 'SSO' : 'Password'}</dd>
				</div>
			</dl>
		</SettingsCard>

		{#if user.hasPassword !== false}
			<SettingsCard title="Password">
				<form id="portal-password-form" onsubmit={(e) => {
					e.preventDefault();
					changePassword();
				}}>
					<Note class="mb-2">{MIN_PASSWORD} to {MAX_PASSWORD} characters</Note>
					<PasswordField bind:value={currentPassword} required width="full">Current password</PasswordField>
					<PasswordField
						bind:value={newPassword}
						required
						minLength={MIN_PASSWORD}
						maxLength={MAX_PASSWORD}
						width="full">New password</PasswordField
					>
					<PasswordField bind:value={repeatPassword} required width="full">Repeat new password</PasswordField>
					<button type="submit" class="hidden" tabindex="-1" aria-hidden="true"></button>
					{#if passwordError}
						<Note role="alert" class="mt-2">{passwordError}</Note>
					{:else if passwordSaved}
						<Note role="status" class="mt-2">Password changed, other sessions signed out</Note>
					{/if}
				</form>
				{#snippet footer()}
					<Button
						type="button"
						backgroundColor={ACCENT_BUTTON}
						size="large"
						disabled={isSaving || !currentPassword || !newPassword || !repeatPassword}
						onclick={changePassword}>Change password</Button
					>
				{/snippet}
			</SettingsCard>
		{/if}

		{#if canManagePasskeys}
			<SettingsCard title="Passkeys" description="Sign in with the screen lock of your device or a security key.">
				<div data-section="passkeys">
					{#if passkeys.length}
						<ul class="divide-y divide-gray-200 dark:divide-gray-700 text-sm">
							{#each passkeys as passkey (passkey.id)}
								<li class="flex items-start justify-between gap-4 py-3">
									<div class="min-w-0">
										<p class="font-semibold text-slate-800 dark:text-gray-100 break-words">{passkey.name}</p>
										<p class="text-slate-500 dark:text-gray-400 break-all">Registered for {passkey.rpId}</p>
										<p class="text-slate-500 dark:text-gray-400">
											Added {formatDate(passkey.createdAt)}, last used {passkey.lastUsedAt
												? formatShortDateTime(passkey.lastUsedAt)
												: 'never'}
										</p>
									</div>
									<button
										type="button"
										class="pc-focus shrink-0 rounded-sm text-sm font-semibold uppercase text-red-700 dark:text-red-400 hover:underline"
										onclick={() => openRemovePasskey(passkey)}>Remove</button
									>
								</li>
							{/each}
						</ul>
					{:else}
						<Note boxed>No passkeys added</Note>
					{/if}
					{#if !browserSupportsPasskeys}
						<Note class="mt-2">This browser can not use passkeys on this page</Note>
					{/if}
				</div>
				{#snippet footer()}
					{#if browserSupportsPasskeys}
						<Button type="button" backgroundColor={ACCENT_BUTTON} size="large" onclick={openAddPasskey}
							>Add passkey</Button
						>
					{/if}
				{/snippet}
			</SettingsCard>
		{/if}
	</div>

	<section class="mt-8" data-section="sessions">
		<SubHeadline>Sessions</SubHeadline>
		<div class="mt-4">
			<Table
				columns={[
					{ column: 'Signed in', size: 'medium', hideBelow: 'sm' },
					{ column: 'Last seen', size: 'medium', compact: true },
					{ column: 'IP address', size: 'medium', hideBelow: 'md' },
					{ column: 'Browser', size: 'xlarge', hideBelow: 'lg' },
					{ column: 'Method', size: 'small', hideBelow: 'md' }
				]}
				sortable={['Signed in', 'Last seen']}
				hasData={sessions.length > 0}
				plural="sessions"
				pagination={sessionParams}
				noSearch
				isGhost={sessionsLoading}
				hasNextPage={sessionsNext}
			>
				{#each sessions as s (s.id)}
					<TableRow>
						<!-- phones show Last seen only, the date wraps -->
						<TableCell value={formatShortDateTime(s.createdAt)} hideBelow="sm" />
						<TableCell value={formatShortDateTime(s.lastSeenAt)} wrap />
						<TableCell value={s.ipAddress} hideBelow="md" />
						{#if s.userAgent}
							<TableCell hideBelow="lg"><span title={s.userAgent}>{parseUserAgent(s.userAgent)}</span></TableCell>
						{:else}
							<TableCell value="" hideBelow="lg" />
						{/if}
						<TableCell value={s.authMethod === 'sso' ? 'SSO' : 'Password'} hideBelow="md" />
						<TableCellEmpty />
						<TableCellAction>
							{#if s.current}
								<Tag title="The session you use now">Current</Tag>
							{:else}
								<button
									type="button"
									class="pc-focus rounded-sm text-sm font-semibold uppercase text-red-700 dark:text-red-400 hover:underline disabled:opacity-50"
									disabled={revoking === s.id}
									onclick={() => revoke(s)}>Revoke</button
								>
							{/if}
						</TableCellAction>
					</TableRow>
				{/each}
			</Table>
		</div>
	</section>

	<Modal headerText="Add passkey" visible={isAddPasskeyVisible} onClose={closeAddPasskey}>
		<form
			class="w-[28rem] max-w-full py-4"
			onsubmit={(e) => {
				e.preventDefault();
				addPasskey();
			}}
		>
			<Note class="mb-2">Confirm your password. Your browser then asks you to create the passkey.</Note>
			<PasswordField bind:value={addPasskeyPassword} required width="full">Password</PasswordField>
			<TextField optional maxLength={64} width="full" placeholder="e.g. Work laptop" bind:value={addPasskeyName}
				>Name</TextField
			>
			{#if addPasskeyError}
				<Note role="alert" class="mt-2">{addPasskeyError}</Note>
			{/if}
			<div
				class="sticky bottom-0 -mx-4 sm:-mx-8 mt-4 px-4 sm:px-8 py-4 border-t-2 border-gray-200 dark:border-gray-700 bg-white dark:bg-gray-800 flex flex-wrap justify-end gap-2 transition-colors duration-200"
			>
				<Button variant="secondary" size="small" type="button" onclick={closeAddPasskey}>Cancel</Button>
				<Button
					type="submit"
					backgroundColor={ACCENT_BUTTON}
					size="medium"
					disabled={isPasskeyBusy || !addPasskeyPassword}>Add passkey</Button
				>
			</div>
		</form>
	</Modal>

	<Modal headerText="Remove passkey" visible={isRemovePasskeyVisible} onClose={closeRemovePasskey}>
		<form
			class="w-[28rem] max-w-full py-4"
			onsubmit={(e) => {
				e.preventDefault();
				removePasskey();
			}}
		>
			<Note class="mb-2"
				>Removes <span class="font-semibold">{removePasskeyTarget?.name}</span>. Confirm with your password.</Note
			>
			<PasswordField bind:value={removePasskeyPassword} required width="full">Password</PasswordField>
			{#if removePasskeyError}
				<Note role="alert" class="mt-2">{removePasskeyError}</Note>
			{/if}
			<div
				class="sticky bottom-0 -mx-4 sm:-mx-8 mt-4 px-4 sm:px-8 py-4 border-t-2 border-gray-200 dark:border-gray-700 bg-white dark:bg-gray-800 flex flex-wrap justify-end gap-2 transition-colors duration-200"
			>
				<Button variant="secondary" size="small" type="button" onclick={closeRemovePasskey}>Cancel</Button>
				<Button type="submit" variant="danger" size="medium" disabled={isPasskeyBusy || !removePasskeyPassword}
					>Remove</Button
				>
			</div>
		</form>
	</Modal>
</main>
