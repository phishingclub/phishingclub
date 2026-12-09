<script>
	import { api } from '$lib/api/apiProxy.js';
	import { onMount } from 'svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import PasswordField from '$lib/components/PasswordField.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableCellCheck from '$lib/components/table/TableCellCheck.svelte';

	// services

	// data
	let form = $state(null);
	let formValues = $state({
		id: null,
		username: null,
		email: null,
		fullname: null,
		password: null
	});
	let users = $state.raw([]);
	let usersHasNextPage = $state(true);
	let modalError = $state('');
	const tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(false);
	let modalMode = $state(null);

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	let isDeleteAllSessionsVisible = $state(false);
	let deleteAllSessionsValues = $state({
		userID: null,
		username: null
	});

	let modalText = $derived(getModalText('user', modalMode));

	// hooks
	onMount(() => {
		refreshUsers();
		tableURLParams.onChange(refreshUsers);
		return () => {
			tableURLParams.unsubscribe();
		};
	});

	// component logic
	const refreshUsers = async () => {
		try {
			isTableLoading = true;
			const result = await getUsers();
			users = result.rows;
			usersHasNextPage = result.hasNextPage;
		} catch (e) {
			addToast('Failed to load users', 'Error');
			console.error('Failed to load users', e);
		} finally {
			isTableLoading = false;
		}
	};

	const getUsers = async () => {
		try {
			const res = await api.user.getAll(tableURLParams);
			if (res.success) {
				return res.data;
			}
			throw res.error;
		} catch (e) {
			addToast('Failed to load users', 'Error');
			console.error('failed to get users', e);
		}
		return [];
	};

	/** @param {string} id */
	const refreshUser = async (id) => {
		try {
			const res = await api.user.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			formValues.username = res.data.username;
			formValues.email = res.data.email;
			formValues.fullname = res.data.name;
			return;
		} catch (e) {
			addToast('Failed to load user', 'Error');
			console.error('failed to get user', e);
		}
	};

	const onSubmit = async () => {
		try {
			isSubmitting = true;
			if (modalMode === 'create') {
				await create();
				return;
			} else {
				await update();
				return;
			}
		} finally {
			isSubmitting = false;
		}
	};

	const create = async () => {
		try {
			const res = await api.user.create({
				fullname: formValues.fullname,
				email: formValues.email,
				username: formValues.username,
				password: formValues.password
			});
			if (res.success) {
				form.reset();
				addToast('User created', 'Success');
				closeModal();
				refreshUsers();
				return;
			}
			modalError = res.error;
		} catch (err) {
			addToast('Failed to create user ', 'Error');
			console.error('failed to create user:', err);
		}
	};

	const update = async () => {
		try {
			const res = await api.user.updateByID({
				id: formValues.id,
				fullname: formValues.fullname,
				email: formValues.email,
				username: formValues.username
			});
			if (!res.success) {
				modalError = res.error;
				return;
			}
			addToast('User updated', 'Success');
			closeModal();
			refreshUsers();
		} catch (err) {
			addToast('Failed to update user ', 'Error');
			console.error('failed to update user:', err);
		}
	};

	const openDeleteAlert = async (user) => {
		isDeleteAlertVisible = true;
		deleteValues.id = user.id;
		deleteValues.username = user.username;
	};

	const openDeleteAllSessionsAlert = async (user) => {
		isDeleteAllSessionsVisible = true;
		deleteAllSessionsValues.userID = user.id;
		deleteAllSessionsValues.username = user.username;
	};

	const revokeAllSessions = async () => {
		const action = api.user.invalidateSessions(deleteAllSessionsValues.userID);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
			})
			.catch((e) => {
				console.error('failed to revoke session', e);
			});
		return action;
	};

	/** @param {string} id */
	const onClickDelete = async (id) => {
		const action = api.user.delete(id);
		action
			.then((res) => {
				if (res.success) {
					refreshUsers();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete user:', e);
			});

		return action;
	};

	const openCreateModal = async () => {
		modalMode = 'create';
		isModalVisible = true;
	};

	const closeModal = () => {
		isModalVisible = false;
		modalError = '';
		form.reset();
	};

	/** @param {string} id */
	const showEditModal = async (id) => {
		modalMode = 'update';
		formValues.id = id;
		await refreshUser(id);
		isModalVisible = true;
	};
</script>

<HeadTitle title="Users" />
<main>
	<Headline docSlug="settings">Users</Headline>
	<div class="flex flex-wrap gap-3 mt-6 mb-10 [&>button]:m-0">
		<BigButton onclick={openCreateModal}>New user</BigButton>
	</div>

	<Table
		reserveSelect
		columns={[
			{ column: 'Username', size: 'medium' },
			{ column: 'Name', size: 'large' },
			{ column: 'Email', size: 'large' },
			{ column: 'SSO', size: 'small', alignText: 'center' }
		]}
		sortable={['Username', 'Name', 'Email']}
		hasData={!!users.length}
		hasNextPage={usersHasNextPage}
		plural="users"
		pagination={tableURLParams}
		isGhost={isTableLoading}
	>
		{#each users as user}
			<TableRow>
				<TableCell wrap>
					<button
						onclick={() => {
							showEditModal(user.id);
						}}
						class="block w-full py-1 text-left"
					>
						{user.username}
					</button></TableCell
				>
				<TableCell value={user.name} />
				<TableCell value={user.email} />
				<TableCellCheck value={!!user.ssoID} />
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableUpdateButton onclick={() => showEditModal(user.id)} />
						<TableDeleteButton
							name="Delete all sessions"
							onclick={() => openDeleteAllSessionsAlert(user)}
						/>
						<TableDeleteButton onclick={() => openDeleteAlert(user)} />
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>

	<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<TextField
						required
						minLength={5}
						maxLength={255}
						toolTipText="5 to 255 characters"
						bind:value={formValues.username}
						placeholder="e.g. alice">Username</TextField
					>
					<TextField
						required
						minLength={1}
						maxLength={64}
						bind:value={formValues.fullname}
						placeholder="e.g. Alice">Name</TextField
					>
					<TextField
						required
						minLength={1}
						maxLength={64}
						type="email"
						bind:value={formValues.email}
						placeholder="e.g. alice@example.com">Email</TextField
					>
					{#if modalMode === 'create'}
						<PasswordField
							required
							minLength={16}
							maxLength={64}
							toolTipText="16 to 64 characters"
							bind:value={formValues.password}
							placeholder="At least 16 characters">Password</PasswordField
						>
					{/if}
				</FormColumn>
			</FormColumns>
			<FormError message={modalError} />
			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<DeleteAlert
		confirm
		name={deleteValues.username}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
	<DeleteAlert
		list={[]}
		name={`all sessions for '${deleteAllSessionsValues.username}'`}
		onClick={() => revokeAllSessions()}
		bind:isVisible={isDeleteAllSessionsVisible}
		permanent={false}
	></DeleteAlert>
</main>
