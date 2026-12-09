<script>
	import { api } from '$lib/api/apiProxy.js';
	import { onDestroy, onMount } from 'svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Headline from '$lib/components/Headline.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import { addToast } from '$lib/store/toast';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import Modal from '$lib/components/Modal.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import Alert from '$lib/components/Alert.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TextareaField from '$lib/components/TextareaField.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';

	// bindings
	let form = $state(null);
	const formValues = $state({
		name: null,
		comment: null
	});
	// data
	let modalError = $state('');
	let companies = $state.raw([]);
	let companiesHasNextPage = $state(true);
	const tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(true);

	let isExportSharedModalVisible = $state(false);

	// hooks
	onMount(() => {
		refreshCompanies();
		tableURLParams.onChange(refreshCompanies);
		return () => {
			tableURLParams.unsubscribe();
		};
	});

	// while a listed company is being deleted in the background the list is
	// read again until it is gone
	const deletingRefreshEvery = 5000;
	let deletingTimer = null;
	let isDestroyed = false;
	const watchDeleting = (rows) => {
		if (isDestroyed || !rows.some((c) => c.deletingAt)) {
			clearTimeout(deletingTimer);
			deletingTimer = null;
			return;
		}
		if (deletingTimer) return;
		deletingTimer = setTimeout(async () => {
			await refreshCompanies(false);
			deletingTimer = null;
			watchDeleting(companies);
		}, deletingRefreshEvery);
	};
	$effect(() => {
		watchDeleting(companies);
	});
	onDestroy(() => {
		isDestroyed = true;
		clearTimeout(deletingTimer);
		deletingTimer = null;
	});

	// component logic
	// a failed read keeps the rows shown. A background refresh toasts only
	// the first failure in a row, not one every few seconds
	let refreshFailing = false;
	const refreshCompanies = async (showLoading = true) => {
		const background = showLoading === false;
		try {
			isTableLoading = !background;
			const res = await api.company.getAll(tableURLParams);
			if (!res.success) {
				throw res.error;
			}
			companies = res.data?.rows ?? [];
			companiesHasNextPage = !!res.data?.hasNextPage;
			refreshFailing = false;
		} catch (e) {
			if (!background || !refreshFailing) {
				addToast('Failed to get companies', 'Error');
			}
			refreshFailing = true;
			console.error('failed to get companies', e);
		} finally {
			isTableLoading = false;
		}
	};

	const onSubmit = async () => {
		try {
			isSubmitting = true;
			await create();
		} finally {
			isSubmitting = false;
		}
	};

	const create = async () => {
		modalError = '';
		try {
			const res = await api.company.create(formValues.name, formValues.comment);
			if (!res.success) {
				modalError = res.error;
				return;
			}
			addToast('Company created', 'Success');
			closeModal();
		} catch (e) {
			addToast('Failed to create company', 'Error');
			console.error('failed to create company:', e);
		}
		refreshCompanies();
	};

	const openCreateModal = () => {
		modalError = '';
		formValues.name = null;
		formValues.comment = null;
		isModalVisible = true;
	};

	const closeModal = () => {
		modalError = '';
		isModalVisible = false;
		formValues.name = null;
		formValues.comment = null;
		form.reset();
	};

	const openExportSharedModal = () => {
		isExportSharedModalVisible = true;
	};

	const onConfirmExportShared = async () => {
		try {
			showIsLoading();
			api.company.export();
			isExportSharedModalVisible = false;
			return { success: true };
		} catch (e) {
			addToast('Failed to export shared events', 'Error');
			console.error('failed to export shared events', e);
			return { success: false, error: e };
		} finally {
			hideIsLoading();
		}
	};
</script>

<HeadTitle title="Companies" />
<main>
	<Headline docSlug="companies">Companies</Headline>
	<div class="flex flex-wrap gap-3 mt-6 mb-10 [&>button]:m-0">
		<BigButton onclick={openCreateModal}>New company</BigButton>
		<BigButton variant="secondary" onclick={openExportSharedModal}>Export shared</BigButton>
	</div>
	<Table
		reserveSelect
		columns={[
			{ column: 'Name', size: 'large' },
			{ column: 'Portal', size: 'small' }
		]}
		sortable={['name']}
		hasData={!!companies.length}
		hasNextPage={companiesHasNextPage}
		plural="companies"
		pagination={tableURLParams}
		hasActions={false}
		isGhost={isTableLoading}
	>
		{#each companies as company}
			<TableRow>
				<TableCell wrap>
					<a
						class="pc-cell-link w-full !flex items-center gap-2 py-1"
						href={`/company/${company.id}`}
						title="Open {company.name}"
					>
						<span class="truncate">{company.name}</span>
						{#if company.deletingAt}
							<StatusBadge
								tone={company.deleteFailure ? 'danger' : 'neutral'}
								title={company.deleteFailure
									? `The delete is waiting: ${company.deleteFailure}. Remove it and the delete continues on its own.`
									: 'The company is deleted in the background with everything in it'}
								>Deleting</StatusBadge
							>
						{/if}
					</a>
				</TableCell>
				<TableCell>
					<div>
						{#if company.portalState === 'on'}
							<StatusBadge tone="success">On</StatusBadge>
						{:else if company.portalState === 'off'}
							<StatusBadge tone="neutral">Off</StatusBadge>
						{/if}
					</div>
				</TableCell>
			</TableRow>
		{/each}
	</Table>

	<Modal headerText="New company" visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<div class="w-full sm:w-[28rem]">
						<TextField
							id="company-name"
							required
							minLength={1}
							maxLength={64}
							width="full"
							bind:value={formValues.name}
							placeholder="e.g. Alice's Enterprise Solutions">Name</TextField
						>
						<TextareaField
							id="company-comment"
							optional
							fullWidth
							height="large"
							maxLength={1000000}
							bind:value={formValues.comment}
							placeholder="Notes about this company">Comment</TextareaField
						>
					</div>
				</FormColumn>
			</FormColumns>
			<FormError message={modalError} />
			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>

	<Alert
		headline="Export shared data"
		bind:visible={isExportSharedModalVisible}
		onConfirm={onConfirmExportShared}
	>
		<div>
			<p class="mb-4">Are you sure you want to export all shared data?</p>
			<p class="text-sm text-gray-500">
				This will download a ZIP file containing all recipients and campaign events that are not
				assigned to any specific company.
			</p>
		</div>
	</Alert>
</main>
