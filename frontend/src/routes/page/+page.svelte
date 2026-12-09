<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import { page } from '$app/stores';
	import { api } from '$lib/api/apiProxy.js';
	import { onMount, untrack } from 'svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import { addToast } from '$lib/store/toast';
	import { AppStateService } from '$lib/service/appState';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import InstalledResourceBadge from '$lib/components/InstalledResourceBadge.svelte';
	import TableFilterSelect from '$lib/components/table/TableFilterSelect.svelte';
	import TagField from '$lib/components/TagField.svelte';
	import {
		installedResources,
		loadInstalledResources,
		tagOptionsFor
	} from '$lib/store/installedResources.js';
	import {
		loadOwnTags,
		newFormTagLoader,
		mergeTagOptions,
		readTagFilter,
		saveOwnTags,
		writeTagFilter
	} from '$lib/utils/tagFilter.js';
	import FormGrid from '$lib/components/FormGrid.svelte';

	import BigButton from '$lib/components/BigButton.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableCellScope from '$lib/components/table/TableCellScope.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import Editor from '$lib/components/editor/Editor.svelte';
	import TableCellCheckbox from '$lib/components/table/TableCellCheckbox.svelte';
	import BulkActionBar from '$lib/components/table/BulkActionBar.svelte';
	import {
		createTableSelection,
		headerSelectionState,
		runBulkDelete
	} from '$lib/service/tableSelection.js';
	import { fetchAllRows } from '$lib/utils/api-utils';
	import { BiMap } from '$lib/utils/maps';
	import AutoRefresh from '$lib/components/AutoRefresh.svelte';

	// services
	const appStateService = AppStateService.instance;

	// bindings
	let form = $state.raw(null);
	let formValues = $state({
		id: null,
		name: null,
		content: null
	});
	let isSubmitting = $state(false);

	// data
	const tableURLParams = newTableURLParams();

	// the tag filter keeps the rows that carry the tag
	let tagFilter = $state(readTagFilter());
	// the tags come with the installed resources, loaded here so the filter
	// shows on an empty list too
	loadInstalledResources();
	// the tags admins gave the rows, by row id, and the ones in use on the list
	let ownTags = $state.raw({});
	let ownTagNames = $state.raw([]);
	let ownTagSeq = 0;
	const refreshOwnTags = async (rows) => {
		const seq = ++ownTagSeq;
		const res = await loadOwnTags('page', rows, contextCompanyID);
		// a newer list may have loaded meanwhile
		if (seq !== ownTagSeq) return;
		ownTags = res.tags;
		ownTagNames = res.names;
	};
	const tagOptions = $derived(
		mergeTagOptions(tagOptionsFor($installedResources, 'page'), ownTagNames, tagFilter)
	);
	// the tags in the form of the entity being created or edited
	let formTags = $state([]);
	// false while the tags of the edited entity are not read, they are then
	// neither edited nor saved
	let formTagsReady = $state(true);
	const formTagLoader = newFormTagLoader('page');
	const resetFormTags = () => {
		formTagLoader.reset();
		formTags = [];
		formTagsReady = true;
	};
	const loadFormTags = async (id) => {
		resetFormTags();
		if (!id) return;
		formTagsReady = false;
		const tags = await formTagLoader.load(id);
		if (tags === null) return;
		formTags = tags;
		formTagsReady = true;
	};
	const onTagFilterChange = async () => {
		await writeTagFilter(tagFilter);
		if (tableURLParams.currentPage !== 1) {
			tableURLParams.currentPage = 1;
		} else {
			refreshPages();
		}
	};
	let contextCompanyID = $state(null);
	let pages = $state.raw([]);
	$effect.pre(() => {
		const rows = pages;
		untrack(() => refreshOwnTags(rows));
	});
	let pagesHasNextPage = $state(true);

	// multi select
	const selection = createTableSelection();
	let isBulkDeleteAlertVisible = $state(false);
	const isRowDisabled = (p) => globalButtonDisabledAttributes(p, contextCompanyID).disabled;
	const selectablePageIds = $derived(
		pages
			.filter((p) => !globalButtonDisabledAttributes(p, contextCompanyID).disabled)
			.map((p) => p.id)
	);
	const headerState = $derived(headerSelectionState($selection, selectablePageIds));
	const showMultiSelect = $derived(pages.length > 0);
	const onClickBulkDelete = async () => {
		await runBulkDelete({ ids: [...$selection], deleteFn: api.page.delete, noun: 'page' });
		await refreshPages();
		return { success: true };
	};
	let domainMap = $state.raw(new BiMap({}));
	let formError = $state('');
	let isModalVisible = $state(false);
	let isPageTableLoading = $state(false);
	let modalMode = $state(null);
	const modalText = $derived(getModalText('page', modalMode));

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	// hooks
	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID;
		}
		refreshPages();
		tableURLParams.onChange(() => {
			tagFilter = readTagFilter();
			refreshPages();
		});
		(async () => {
			const editID = $page.url.searchParams.get('edit');
			if (editID) {
				await openUpdateModal(editID);
			}
		})();
		return () => {
			tableURLParams.unsubscribe();
		};
	});

	// component logic
	const refreshPages = async (showLoading = true) => {
		try {
			if (showLoading) {
				isPageTableLoading = true;
			}
			selection.clear();
			const res = await getPages();
			pages = res.rows;
			pagesHasNextPage = res.hasNextPage;
		} catch (e) {
			addToast('Failed to load pages', 'Error');
			console.error('Failed to load pages', e);
		} finally {
			if (showLoading) {
				isPageTableLoading = false;
			}
		}
	};

	const refreshAllDomains = async () => {
		const domains = await fetchAllRows((options) => {
			return api.domain.getAllSubsetWithoutProxies(options, contextCompanyID);
		});
		domainMap = BiMap.FromArrayOfObjects(domains);
	};

	const getPages = async () => {
		try {
			const res = await api.page.getOverviews(tableURLParams, contextCompanyID, tagFilter);
			if (res.success) {
				return res.data;
			}
			throw res.error;
		} catch (e) {
			addToast('Failed to load pages', 'Error');
			console.error('failed to get pages', e);
		}
		return [];
	};

	/** @param {string} id */
	const getPage = async (id) => {
		try {
			const res = await api.page.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load page', 'Error');
			console.error('failed to get page', e);
		}
	};

	const onSubmit = async (event) => {
		try {
			isSubmitting = true;
			const saveOnly = event?.saveOnly || false;
			if (modalMode === 'create' || modalMode === 'copy') {
				await create();
				return;
			} else {
				await update(saveOnly);
				return;
			}
		} finally {
			isSubmitting = false;
		}
	};

	const create = async () => {
		try {
			const res = await api.page.create(formValues.name, formValues.content, contextCompanyID);
			if (!res.success) {
				formError = res.error;
				return;
			}
			formError = '';
			// the entity exists now, a failed tag save is told on its own
			await saveOwnTags('page', res.data?.id, formTags);
			addToast('Page created', 'Success');
			closeModal();
			refreshPages();
		} catch (err) {
			addToast('Failed to create page', 'Error');
			console.error('failed to create page:', err);
		}
	};

	const update = async (saveOnly = false) => {
		try {
			const updateData = {
				name: formValues.name,
				content: formValues.content
			};

			const res = await api.page.update(formValues.id, updateData);
			if (!res.success) {
				formError = res.error;
				return;
			}
			formError = '';
			// a failed tag save keeps the form open with the tags in it
			if (formTagsReady && !(await saveOwnTags('page', formValues.id, formTags))) {
				return;
			}
			addToast(saveOnly ? 'Page saved' : 'Page updated', 'Success');
			if (!saveOnly) {
				closeModal();
				// only refresh the table when actually closing the modal
				refreshPages();
			}
		} catch (e) {
			addToast(saveOnly ? 'Failed to save page' : 'Failed to update page', 'Error');
			console.error('failed to update page', e);
		}
	};

	/** @param {string} id */
	const onClickDelete = async (id) => {
		const action = api.page.delete(id);
		action
			.then((res) => {
				if (res.success) {
					refreshPages();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete page:', e);
			});
		return action;
	};

	const openCreateModal = () => {
		modalMode = 'create';
		resetFormTags();
		refreshAllDomains();
		isModalVisible = true;
	};

	const closeModal = () => {
		isModalVisible = false;
		resetFormTags();
		formValues.content = '';
		formValues.name = '';
		formValues.id = '';
		form.reset();
		formError = '';
	};

	/** @param {string} id */
	const openUpdateModal = async (id) => {
		modalMode = 'update';
		refreshAllDomains();
		showIsLoading();

		// Reset form values first
		formValues = {
			id: null,
			name: null,
			content: null
		};

		try {
			const page = await getPage(id);
			const r = globalButtonDisabledAttributes(page, contextCompanyID);
			if (r.disabled) {
				hideIsLoading();
				return;
			}

			assignPage(page);
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to load page', 'Error');
			console.error('failed to get page', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'copy';
		showIsLoading();

		// Reset form values first
		formValues = {
			id: null,
			name: null,
			content: null
		};

		try {
			const page = await getPage(id);
			assignPage(page);
			formValues.id = null; // Clear ID for copy
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to load page', 'Error');
			console.error('failed to get page', e);
		} finally {
			hideIsLoading();
		}
	};

	const openDeleteAlert = async (page) => {
		isDeleteAlertVisible = true;
		deleteValues.id = page.id;
		deleteValues.name = page.name;
	};

	const assignPage = (page) => {
		formValues.id = page.id;
		loadFormTags(page.id);
		formValues.name = page.name;
		formValues.content = page.content || '';
	};

	/** @param {*} event */
	const onSetFile = (event) => {
		// read file from event
		const file = event.target.files[0];
		const reader = new FileReader();
		reader.onload = (e) => {
			formValues.content = e.target.result;
		};
		reader.readAsText(file);
		formValues.content = file;
		// reset field
		event.target.value = '';
	};

	// texts leave out programs in the modes that hide them
	const showPrograms = $derived(showsSimulation($displayMode));
</script>

<HeadTitle title="Pages" />
<main>
	<div class="flex flex-wrap items-center justify-between gap-3">
		<Headline docSlug="pages">Pages</Headline>
		<AutoRefresh
			isLoading={false}
			onRefresh={() => {
				refreshPages(false);
			}}
		/>
	</div>
	<BigButton onclick={openCreateModal}>New Page</BigButton>
	<BulkActionBar
		count={$selection.size}
		noun="page"
		ondelete={() => (isBulkDeleteAlertVisible = true)}
		onclear={() => selection.clear()}
	/>
	<Table
		selectable
		{headerState}
		ontoggleAll={(detail) => selection.setPageSelection(selectablePageIds, detail)}
		columns={[
			{ column: 'Name', size: 'large' },
			...(contextCompanyID ? [{ column: 'Scope', size: 'small' }] : [])
		]}
		sortable={['Name', ...(contextCompanyID ? ['scope'] : [])]}
		hasData={!!pages.length}
		hasNextPage={pagesHasNextPage}
		plural="pages"
		pagination={tableURLParams}
		isGhost={isPageTableLoading}
	>
		{#snippet toolbar()}
			{#if tagOptions.length}
				<TableFilterSelect
					label="Tag"
					options={tagOptions}
					bind:value={tagFilter}
					onchange={onTagFilterChange}
				/>
			{/if}
		{/snippet}
		{#each pages as page}
			<TableRow>
				{#if showMultiSelect}
					<TableCellCheckbox
						checked={$selection.has(page.id)}
						disabled={isRowDisabled(page)}
						onchange={() => selection.toggle(page.id)}
					/>
				{/if}
				<TableCell wrap>
					<button
						onclick={() => {
							openUpdateModal(page.id);
						}}
						{...globalButtonDisabledAttributes(page, contextCompanyID)}
						title={page.name}
						class="block w-full py-1 text-left"
					>
						{page.name}
					</button>
					<InstalledResourceBadge
						resourceType="page"
						resourceId={page.id}
						variant="tags"
						ownTags={ownTags[page.id]}
					/>
				</TableCell>
				{#if contextCompanyID}
					<TableCellScope companyID={page.companyID} />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableUpdateButton
							onclick={() => openUpdateModal(page.id)}
							{...globalButtonDisabledAttributes(page, contextCompanyID)}
						/>
						<TableCopyButton title={'Copy'} onclick={() => openCopyModal(page.id)} />
						<TableDeleteButton
							onclick={() => openDeleteAlert(page)}
							{...globalButtonDisabledAttributes(page, contextCompanyID)}
						></TableDeleteButton>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>
	<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		{#if modalMode === 'update'}
			<InstalledResourceBadge resourceType="page" resourceId={formValues.id} variant="notice" />
		{/if}
		<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting} {modalMode}>
			<Editor contentType="page" {domainMap} bind:value={formValues.content}>
				<div class="grid w-full grid-cols-1 gap-x-6 md:grid-cols-2">
					<TextField
						minLength={1}
						maxLength={64}
						required
						width="full"
						bind:value={formValues.name}
						placeholder="Intranet login">Name</TextField
					>
					<div>
						<TagField
							bind:value={formTags}
							options={tagOptions.map((o) => o.value)}
							resourceType="page"
							resourceId={modalMode === 'update' ? formValues.id : null}
							disabled={!formTagsReady}
						/>
					</div>
				</div>
			</Editor>
			<FormError message={formError} />
			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<DeleteAlert
		list={[
			'Templates using this page will become unusable',
			'Scheduled or active campaigns using this page will be cancelled',
			...(showPrograms ? ['Programs stop sending templates that use this page'] : []),
			'A page used as deny or evasion page by an open campaign or program cannot be deleted. Closed ones lose the deny page, evasion page and filters'
		]}
		name={deleteValues.name}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
	<DeleteAlert
		title="Delete pages"
		list={[
			'Templates using these pages will become unusable',
			'Scheduled or active campaigns using these pages will be cancelled',
			...(showPrograms ? ['Programs stop sending templates that use these pages'] : []),
			'Pages used as deny or evasion page by an open campaign or program cannot be deleted. Closed ones lose the deny page, evasion page and filters'
		]}
		name={`${$selection.size} page${$selection.size === 1 ? '' : 's'}`}
		onClick={onClickBulkDelete}
		confirm
		bind:isVisible={isBulkDeleteAlertVisible}
	></DeleteAlert>
</main>
