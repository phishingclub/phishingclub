<script>
	import { page } from '$app/stores';
	import { api } from '$lib/api/apiProxy.js';
	import { onMount } from 'svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import Headline from '$lib/components/Headline.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import { addToast } from '$lib/store/toast';
	import { AppStateService } from '$lib/service/appState';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import InstalledResourceBadge from '$lib/components/InstalledResourceBadge.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TableCellScope from '$lib/components/table/TableCellScope.svelte';
	import ScriptEditor from '$lib/components/script/ScriptEditor.svelte';

	// services
	const appStateService = AppStateService.instance;

	// data
	let contextCompanyID = $state(null);
	let formValues = $state({
		id: '',
		name: '',
		companyID: '',
		script: ''
	});
	let scripts = $state([]);
	let scriptsHasNextPage = $state(true);
	// the backend returns 404 on every script endpoint when the feature is off
	let featureDisabled = $state(false);

	let modalError = $state('');
	const tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(false);
	let modalMode = $state(null);
	let modalText = $derived(getModalText('script', modalMode));
	// bumped each time the modal opens so the editor remounts with fresh content
	let editorKey = $state(0);

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	onMount(() => {
		if (appStateService.getContext()) {
			contextCompanyID = appStateService.getContext().companyID;
			formValues.companyID = contextCompanyID;
		}
		refreshScripts();
		tableURLParams.onChange(refreshScripts);

		(async () => {
			const editID = $page.url.searchParams.get('edit');
			if (editID) {
				await openEditModal(editID);
			}
		})();

		return () => {
			tableURLParams.unsubscribe();
		};
	});

	const refreshScripts = async () => {
		try {
			isTableLoading = true;
			const result = await getScripts();
			scripts = result.rows;
			scriptsHasNextPage = result.hasNextPage;
		} catch (e) {
			console.error(e);
		} finally {
			isTableLoading = false;
		}
	};

	const getScripts = async () => {
		const res = await api.script.getAll(tableURLParams, contextCompanyID);
		if (res.success) {
			featureDisabled = false;
			return res.data;
		}
		// feature turned off at the server level: show the how-to-enable banner
		// instead of an error toast
		if (res.statusCode === 404) {
			featureDisabled = true;
		} else {
			addToast('Failed to get scripts', 'Error');
			console.error('failed to get scripts', res.error);
		}
		return { rows: [], hasNextPage: false };
	};

	const onSubmit = async (event) => {
		// FormGrid dispatches saveOnly:true on ctrl/cmd+s so the editor saves
		// without closing the modal, matching the remote browser editor
		const saveOnly = event?.saveOnly || false;
		try {
			isSubmitting = true;
			if (modalMode === 'create' || modalMode === 'copy') {
				await onClickCreate(saveOnly);
			} else {
				await onClickUpdate(saveOnly);
			}
		} finally {
			isSubmitting = false;
		}
	};

	const onClickCreate = async (saveOnly = false) => {
		try {
			const res = await api.script.create(formValues);
			if (!res.success) {
				modalError = res.error;
				return;
			}
			modalError = '';
			refreshScripts();
			addToast(saveOnly ? 'Saved script' : 'Created script', 'Success');
			if (saveOnly) {
				// keep the modal open and switch to update mode so a further save
				// edits the same script instead of creating a duplicate
				formValues = { ...formValues, id: res.data.id };
				modalMode = 'update';
			} else {
				closeModal();
			}
		} catch (err) {
			addToast('Failed to create script', 'Error');
			console.error('failed to create script:', err);
		}
	};

	const onClickUpdate = async (saveOnly = false) => {
		try {
			const res = await api.script.update(formValues);
			if (!res.success) {
				modalError = res.error;
				return;
			}
			modalError = '';
			refreshScripts();
			addToast(saveOnly ? 'Saved script' : 'Updated script', 'Success');
			if (!saveOnly) {
				closeModal();
			}
		} catch (err) {
			console.error('failed to update script:', err);
		}
	};

	const openDeleteAlert = async (script) => {
		isDeleteAlertVisible = true;
		deleteValues.id = script.id;
		deleteValues.name = script.name;
	};

	/** @param {string} id */
	const onClickDelete = async (id) => {
		const action = api.script.delete(id);
		action
			.then((res) => {
				if (res.success) {
					refreshScripts();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete script:', e);
			});
		return action;
	};

	const resetForm = () => {
		formValues = {
			id: '',
			name: '',
			companyID: contextCompanyID ?? '',
			script: ''
		};
	};

	const openCreateModal = () => {
		modalMode = 'create';
		resetForm();
		modalError = '';
		editorKey += 1;
		isModalVisible = true;
	};

	/** @param {string} id */
	const openEditModal = async (id) => {
		modalMode = 'update';
		try {
			showIsLoading();
			const script = await api.script.getByID(id);
			if (!script.success) {
				throw script.error;
			}
			const r = globalButtonDisabledAttributes(script, contextCompanyID);
			if (r.disabled) {
				hideIsLoading();
				return;
			}
			formValues = script.data;
			modalError = '';
			editorKey += 1;
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to get script', 'Error');
			console.error('failed to get script:', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'copy';
		try {
			showIsLoading();
			const script = await api.script.getByID(id);
			if (!script.success) {
				throw script.error;
			}
			formValues = script.data;
			formValues.id = null;
			modalError = '';
			editorKey += 1;
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to get script', 'Error');
			console.error('failed to get script:', e);
		} finally {
			hideIsLoading();
		}
	};

	const closeModal = () => {
		isModalVisible = false;
		modalError = '';
	};
</script>

<HeadTitle title="Scripts" />
<main>
	<Headline docSlug="scripts">Scripts</Headline>

	{#if featureDisabled}
		<div
			class="mt-6 max-w-xl rounded-lg border border-gray-200 bg-gray-50 px-6 py-8 dark:border-slate-700 dark:bg-slate-800/50"
		>
			<p class="mb-1 text-sm font-semibold text-gray-800 dark:text-white">Scripts are not enabled</p>
			<p class="mb-3 text-sm text-gray-600 dark:text-slate-400">
				This feature is disabled by default for security reasons. When enabled, any operator with
				access can write scripts that run on the server when campaign events fire, including
				making outbound HTTP requests. Only enable it on instances where every operator is trusted
				as a server admin.
			</p>
			<p class="mb-4 text-sm text-gray-600 dark:text-slate-400">
				To enable it, set <code class="rounded bg-gray-200 px-1 text-gray-800 dark:bg-slate-700 dark:text-slate-200">enabled: true</code>
				in the <code class="rounded bg-gray-200 px-1 text-gray-800 dark:bg-slate-700 dark:text-slate-200">script</code> block of
				<code class="rounded bg-gray-200 px-1 text-gray-800 dark:bg-slate-700 dark:text-slate-200">config.json</code> and restart the service.
			</p>
		</div>
	{:else}
		<BigButton onclick={openCreateModal}>New script</BigButton>
		<Table
		reserveSelect
		columns={[
			{ column: 'Name', size: 'large' },
			...(contextCompanyID ? [{ column: 'Scope', size: 'small' }] : [])
		]}
		sortable={['name', ...(contextCompanyID ? ['scope'] : [])]}
		hasData={!!scripts.length}
		hasNextPage={scriptsHasNextPage}
		plural="scripts"
		pagination={tableURLParams}
		isGhost={isTableLoading}
	>
		{#each scripts as script}
			<TableRow>
				<TableCell wrap>
					<button
						onclick={() => {
							openEditModal(script.id);
						}}
						{...globalButtonDisabledAttributes(script, contextCompanyID)}
						title={script.name}
						class="block w-full py-1 text-left"
					>
						{script.name}
					</button>
				</TableCell>
				{#if contextCompanyID}
					<TableCellScope companyID={script.companyID} />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableUpdateButton
							onclick={() => openEditModal(script.id)}
							{...globalButtonDisabledAttributes(script, contextCompanyID)}
						/>
						<TableCopyButton
							title={'Copy'}
							onclick={() => openCopyModal(script.id)}
							{...globalButtonDisabledAttributes(script, contextCompanyID)}
						/>
						<TableDeleteButton
							onclick={() => openDeleteAlert(script)}
							{...globalButtonDisabledAttributes(script, contextCompanyID)}
						></TableDeleteButton>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>
	{/if}

	<Modal
		headerText={modalText}
		visible={isModalVisible}
		fullscreen={true}
		onClose={closeModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onSubmit} {isSubmitting} {modalMode}>
			<div class="flex flex-col min-h-0 overflow-hidden py-4">
				{#if modalMode === 'update'}
					<div class="flex-none mb-3">
						<InstalledResourceBadge
							resourceType="script"
							resourceId={formValues.id}
							variant="notice"
						/>
					</div>
				{/if}
				<div class="flex-1 min-h-0">
					{#key editorKey}
						<ScriptEditor bind:name={formValues.name} bind:script={formValues.script} />
					{/key}
				</div>
			</div>

			<FormError message={modalError} />

			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>

	<DeleteAlert
		name={deleteValues.name}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
</main>
