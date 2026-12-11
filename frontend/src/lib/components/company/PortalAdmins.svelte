<script>
	import { parseUserAgent } from '$lib/utils/userAgent.js';
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { newTableParams } from '$lib/service/tableParams';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellCheck from '$lib/components/table/TableCellCheck.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDropDownButton from '$lib/components/table/TableDropDownButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import Button from '$lib/components/Button.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import Note from '$lib/components/Note.svelte';
	import Alert from '$lib/components/Alert.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';

	let { companyId } = $props();
	// whether the company signs in with SSO only, picks the create default
	let ssoOnly = false;
	// the SSO linked column only shows while SSO is on
	let ssoEnabled = $state(false);
	const loadSSO = async () => {
		const res = await api.portal.sso.get(companyId);
		const sso = res?.success ? res.data?.sso : null;
		ssoOnly = !!sso?.enabled && !!sso?.ssoOnly;
		ssoEnabled = !!sso?.enabled;
	};

	const tableURLParams = newTableURLParams({
		sortBy: 'name',
		sortOrder: 'asc',
		prefix: 'admins',
		noScroll: true
	});

	let rows = $state.raw([]);
	let hasNextPage = $state(false);
	let isLoading = $state(false);

	const refresh = async () => {
		try {
			isLoading = true;
			const res = await api.portal.admins.getAll(companyId, tableURLParams);
			if (res.success) {
				rows = res.data?.rows ?? [];
				hasNextPage = !!res.data?.hasNextPage;
			} else {
				addToast(res.error ?? 'Failed to load portal users', 'Error');
			}
		} catch (e) {
			console.error('failed to load portal users', e);
			addToast('Failed to load portal users', 'Error');
		} finally {
			isLoading = false;
		}
	};

	onMount(() => {
		refresh();
		loadSSO();
		tableURLParams.onChange(refresh);
		return () => tableURLParams.unsubscribe();
	});

	const isLocked = (a) => !!a.lockedUntil && new Date(a.lockedUntil).getTime() > Date.now();
	const hasMFA = (a) => !!a.totpEnabled || a.passkeys > 0;
	const mfaLabel = (a) => {
		const list = [];
		if (a.totpEnabled) list.push('TOTP');
		if (a.passkeys > 0) list.push('Passkey');
		return list.join(', ');
	};
	const signInMethod = (a) => {
		const base = a.hasPassword ? 'Password' : 'SSO only';
		return hasMFA(a) ? `${base} and ${mfaLabel(a)}` : base;
	};
	const dateTime = (v) => (v ? new Date(v).toLocaleString() : '');

	// create and edit
	let form = $state.raw(null);
	let isFormVisible = $state(false);
	/** @type {'create'|'update'} */
	let formMode = $state('create');
	let formError = $state('');
	let isSubmitting = $state(false);
	let formValues = $state(emptyForm());
	function emptyForm() {
		return { id: null, name: '', username: '', email: '', signIn: 'password' };
	}

	const openCreate = () => {
		formMode = 'create';
		formValues = { ...emptyForm(), signIn: ssoOnly ? 'sso' : 'password' };
		formError = '';
		isFormVisible = true;
	};

	const openEdit = (a) => {
		formMode = 'update';
		formValues = { id: a.id, name: a.name, username: a.username, email: a.email, signIn: '' };
		formError = '';
		isFormVisible = true;
	};

	const closeForm = () => {
		isFormVisible = false;
		formError = '';
	};

	const onSubmit = async () => {
		formError = '';
		isSubmitting = true;
		try {
			if (formMode === 'create') {
				const res = await api.portal.admins.create(companyId, {
					name: formValues.name,
					username: formValues.username,
					email: formValues.email,
					ssoOnly: formValues.signIn === 'sso'
				});
				if (!res.success) {
					formError = res.error;
					return;
				}
				addToast('Portal user created', 'Success');
				closeForm();
				if (res.data?.temporaryPassword) {
					showPassword(formValues.username, res.data.temporaryPassword);
				}
			} else {
				const res = await api.portal.admins.update(companyId, formValues.id, {
					name: formValues.name,
					username: formValues.username,
					email: formValues.email
				});
				if (!res.success) {
					formError = res.error;
					return;
				}
				addToast('Portal user updated', 'Success');
				closeForm();
			}
			refresh();
		} catch (e) {
			console.error('failed to save portal user', e);
			addToast('Failed to save portal user', 'Error');
		} finally {
			isSubmitting = false;
		}
	};

	// a temporary password is shown once, right after it is made
	let isPasswordVisible = $state(false);
	let revealed = $state({ username: '', password: '' });
	const showPassword = (username, password) => {
		revealed = { username, password };
		isPasswordVisible = true;
	};
	const closePassword = () => {
		isPasswordVisible = false;
		revealed = { username: '', password: '' };
	};
	$effect.pre(() => {
		if (!isPasswordVisible && revealed.password) closePassword();
	});
	const copyPassword = async () => {
		try {
			await navigator.clipboard.writeText(revealed.password);
			addToast('Copied', 'Success');
		} catch (e) {
			console.error('failed to copy', e);
			addToast('Failed to copy', 'Error');
		}
	};

	// account actions that need a confirm
	const ACTIONS = {
		password: {
			headline: 'Reset password',
			text: 'Makes a new temporary password, shown once. Signs the user out everywhere.',
			ok: 'Reset password',
			run: (a) => api.portal.admins.resetPassword(companyId, a.id),
			done: 'Password reset'
		},
		setpassword: {
			headline: 'Set password',
			text: 'Makes a temporary password, shown once, so the user can also sign in with a password.',
			ok: 'Set password',
			run: (a) => api.portal.admins.resetPassword(companyId, a.id),
			done: 'Password set'
		},
		totp: {
			headline: 'Reset MFA',
			text: 'Removes the authenticator app and all passkeys and signs the user out everywhere.',
			ok: 'Reset MFA',
			run: (a) => api.portal.admins.resetTOTP(companyId, a.id),
			done: 'MFA reset'
		},
		unlink: {
			headline: 'Unlink SSO',
			text: 'Removes the SSO link and signs the user out everywhere.',
			ok: 'Unlink',
			run: (a) => api.portal.admins.unlinkSSO(companyId, a.id),
			done: 'SSO unlinked'
		},
		signout: {
			headline: 'Sign out everywhere',
			text: 'Ends every portal session of this user.',
			ok: 'Sign out',
			run: (a) => api.portal.admins.expireSessions(companyId, a.id),
			done: 'Signed out everywhere'
		}
	};
	let isActionVisible = $state(false);
	let actionKey = $state('password');
	let actionTarget = $state.raw(null);
	let action = $derived(ACTIONS[actionKey]);
	const openAction = (key, a) => {
		actionKey = key;
		actionTarget = a;
		isActionVisible = true;
	};
	const onConfirmAction = async () => {
		const target = actionTarget;
		const key = actionKey;
		const res = await ACTIONS[key].run(target);
		if (!res?.success) {
			return { success: false, error: res?.error ?? 'Failed' };
		}
		addToast(ACTIONS[key].done, 'Success');
		refresh();
		if ((key === 'password' || key === 'setpassword') && res.data?.temporaryPassword) {
			showPassword(target.username, res.data.temporaryPassword);
		}
		return { success: true };
	};

	const unlock = async (a) => {
		const res = await api.portal.admins.unlock(companyId, a.id);
		if (!res?.success) {
			addToast(res?.error ?? 'Failed to unlock', 'Error');
			return;
		}
		addToast('Unlocked', 'Success');
		refresh();
	};

	// the live portal sessions of one user
	const sessionParams = newTableParams();
	let isSessionsVisible = $state(false);
	let sessionsTarget = $state.raw(null);
	let sessionRows = $state.raw([]);
	let sessionsHasNextPage = $state(false);
	let isSessionsLoading = $state(false);
	const loadSessions = async () => {
		if (!sessionsTarget) {
			return;
		}
		try {
			isSessionsLoading = true;
			const res = await api.portal.admins.getSessions(companyId, sessionsTarget.id, sessionParams);
			if (res.success) {
				sessionRows = res.data?.rows ?? [];
				sessionsHasNextPage = !!res.data?.hasNextPage;
			} else {
				addToast(res.error ?? 'Failed to load sessions', 'Error');
			}
		} catch (e) {
			console.error('failed to load portal sessions', e);
			addToast('Failed to load sessions', 'Error');
		} finally {
			isSessionsLoading = false;
		}
	};
	sessionParams.onChange(loadSessions);
	const openSessions = (a) => {
		sessionsTarget = a;
		sessionRows = [];
		sessionsHasNextPage = false;
		sessionParams.reset();
		isSessionsVisible = true;
		loadSessions();
	};
	const closeSessions = () => {
		isSessionsVisible = false;
		sessionsTarget = null;
		sessionRows = [];
	};
	const signOutFromSessions = () => {
		const target = sessionsTarget;
		closeSessions();
		openAction('signout', target);
	};
	const methodLabel = (m) => (m === 'sso' ? 'SSO' : 'Password');

	// delete
	let isDeleteVisible = $state(false);
	let deleteTarget = $state.raw(null);
	const openDelete = (a) => {
		deleteTarget = a;
		isDeleteVisible = true;
	};
	const onConfirmDelete = async () => {
		const res = await api.portal.admins.delete(companyId, deleteTarget.id);
		if (res?.success) {
			addToast('Portal user deleted', 'Success');
			refresh();
		}
		return res;
	};
</script>

<BigButton onclick={openCreate}>New portal user</BigButton>

<Table
	columns={[
		{ column: 'Username', size: 'medium' },
		// Email is the only unsized column, so it takes the free width
		{ column: 'Name', size: 'medium' },
		{ column: 'Email' },
		{ column: 'Sign in method', title: 'Sign in', size: 'medium' },
		...(ssoEnabled ? [{ column: 'SSO linked', title: 'SSO linked', size: 'small', alignText: 'center' }] : []),
		{ column: 'Last login', size: 'small' },
		// medium fits the longest state, Change password
		{ column: 'Status', size: 'medium' }
	]}
	sortable={['Username', 'Name', 'Email']}
	hasData={!!rows.length}
	{hasNextPage}
	plural="portal users"
	pagination={tableURLParams}
	isGhost={isLoading}
>
	{#each rows as a (a.id)}
		<TableRow>
			<TableCell wrap>
				<button
					type="button"
					class="block w-full py-1 text-left"
					title={a.username}
					onclick={() => openEdit(a)}>{a.username}</button
				>
			</TableCell>
			<TableCell value={a.name} />
			<TableCell value={a.email} />
			<TableCell value={signInMethod(a)} />
			{#if ssoEnabled}
				<TableCellCheck value={a.ssoLinked} />
			{/if}
			<TableCell isDate isRelative value={a.lastLoginAt} />
			<TableCell>
				<div>
					{#if isLocked(a)}
						<StatusBadge tone="warning" title="Locked until {dateTime(a.lockedUntil)}"
							>Locked</StatusBadge
						>
					{:else if a.requirePasswordRenew}
						<StatusBadge tone="draft" title="Changes the temporary password at the next sign in"
							>Change password</StatusBadge
						>
					{:else}
						<StatusBadge tone="success">Active</StatusBadge>
					{/if}
				</div>
			</TableCell>
			<TableCellEmpty />
			<TableCellAction>
				<TableDropDownEllipsis>
					<TableUpdateButton onclick={() => openEdit(a)} />
					{#if a.hasPassword}
						<TableDropDownButton name="Reset password" onclick={() => openAction('password', a)} />
					{:else}
						<TableDropDownButton
							name="Set password"
							onclick={() => openAction('setpassword', a)}
						/>
					{/if}
					{#if hasMFA(a)}
						<TableDropDownButton name="Reset MFA" onclick={() => openAction('totp', a)} />
					{/if}
					{#if isLocked(a)}
						<TableDropDownButton name="Unlock" onclick={() => unlock(a)} />
					{/if}
					{#if a.ssoLinked}
						<TableDropDownButton name="Unlink SSO" onclick={() => openAction('unlink', a)} />
					{/if}
					<TableDropDownButton name="Sessions" onclick={() => openSessions(a)} />
					<TableDropDownButton
						name="Sign out everywhere"
						onclick={() => openAction('signout', a)}
					/>
					<TableDeleteButton onclick={() => openDelete(a)} />
				</TableDropDownEllipsis>
			</TableCellAction>
		</TableRow>
	{/each}
</Table>

<Modal
	headerText={formMode === 'create' ? 'New portal user' : 'Update portal user'}
	visible={isFormVisible}
	onClose={closeForm}
	{isSubmitting}
>
	<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting}>
		<div class="col-span-3 mx-auto w-full max-w-md">
			<TextField
				id="portal-admin-name"
				required
				minLength={1}
				maxLength={64}
				width="full"
				bind:value={formValues.name}
				placeholder="e.g. Alice Jensen">Name</TextField
			>
			<TextField
				id="portal-admin-username"
				required
				minLength={1}
				maxLength={64}
				pattern="[a-zA-Z0-9]+"
				width="full"
				toolTipText="Letters and digits only. Usernames are unique across companies."
				bind:value={formValues.username}
				placeholder="e.g. alice">Username</TextField
			>
			<TextField
				id="portal-admin-email"
				required
				type="email"
				maxLength={255}
				width="full"
				bind:value={formValues.email}
				placeholder="e.g. alice@example.com">Email</TextField
			>
			{#if formMode === 'create'}
				<SelectSquare
					label="Sign in"
					toolTipText="Password: changed and a passkey or TOTP set up at the first sign in. SSO only: linked by verified email at the first SSO sign in."
					options={[
						{ value: 'password', label: 'Password', description: 'Temporary, shown once' },
						{ value: 'sso', label: 'SSO only', description: 'No password' }
					]}
					bind:value={formValues.signIn}
				/>
			{/if}
			<FormError message={formError} />
			<FormFooter
				closeModal={closeForm}
				{isSubmitting}
				okText={formMode === 'create' ? 'Create' : 'Save'}
			/>
		</div>
	</FormGrid>
</Modal>

<Modal headerText="Temporary password" bind:visible={isPasswordVisible} onClose={closePassword}>
	<div class="w-[32rem] max-w-full py-4 sm:p-6 space-y-4">
		<Note boxed role="status">
			<div class="space-y-3">
				<p class="font-semibold">
					Copy the password for {revealed.username} now. It is not shown again.
				</p>
				<div class="flex items-center gap-2">
					<input
						id="portal-admin-temporary-password"
						type="text"
						readonly
						aria-label="Temporary password"
						value={revealed.password}
						class="flex-1 min-w-0 px-3 py-2 text-sm rounded-md bg-white dark:bg-gray-900/60 border border-gray-300 dark:border-gray-600 text-gray-800 dark:text-gray-200 font-mono focus:outline-none transition-colors duration-200"
					/>
					<Button variant="secondary" size="small" onclick={copyPassword}>Copy</Button>
				</div>
			</div>
		</Note>
		<div class="flex justify-end">
			<Button size="large" onclick={closePassword}>Done</Button>
		</div>
	</div>
</Modal>

<Modal
	headerText="Sessions"
	description={sessionsTarget?.username ?? ''}
	width="xl"
	visible={isSessionsVisible}
	onClose={closeSessions}
>
	<div class="py-4 sm:p-6 space-y-4">
		<Table
			columns={[
				{ column: 'Signed in', size: 'small' },
				{ column: 'Last seen', size: 'small' },
				{ column: 'IP', size: 'small' },
				{ column: 'Browser', size: 'medium' },
				{ column: 'Method', size: 'small' },
				// unsized, so it takes the free width and the table fits the window
				{ column: 'Host' }
			]}
			hasData={!!sessionRows.length}
			hasNextPage={sessionsHasNextPage}
			plural="sessions"
			pagination={sessionParams}
			isGhost={isSessionsLoading}
			hasActions={false}
			noSearch
		>
			{#each sessionRows as s (s.idPrefix + s.createdAt)}
				<TableRow>
					<TableCell isDate isRelative value={s.createdAt} />
					<TableCell isDate isRelative value={s.lastSeenAt} />
					<TableCell value={s.ipAddress} />
					{#if s.userAgent}
						<TableCell><span title={s.userAgent}>{parseUserAgent(s.userAgent)}</span></TableCell>
					{:else}
						<TableCell value="" />
					{/if}
					<TableCell value={methodLabel(s.authMethod)} />
					<TableCell value={s.host} />
				</TableRow>
			{/each}
		</Table>
		<div class="flex justify-end gap-2">
			{#if sessionRows.length}
				<Button variant="secondary" size="large" onclick={signOutFromSessions}
					>Sign out everywhere</Button
				>
			{/if}
			<Button size="large" onclick={closeSessions}>Done</Button>
		</div>
	</div>
</Modal>

<Alert
	headline={action.headline}
	ok={action.ok}
	bind:visible={isActionVisible}
	onConfirm={onConfirmAction}
>
	<p>
		<span class="font-medium text-gray-900 dark:text-gray-300">{actionTarget?.username}</span>: {action.text}
	</p>
</Alert>

<DeleteAlert
	confirm
	list={['The user can no longer sign in to the portal', 'Every portal session of the user ends']}
	name={deleteTarget?.username}
	onClick={onConfirmDelete}
	bind:isVisible={isDeleteVisible}
/>
