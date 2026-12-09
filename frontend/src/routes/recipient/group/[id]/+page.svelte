<script>
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import CsvColumnsHelp from '../../CsvColumnsHelp.svelte';
	import RecipientFormModal from '$lib/components/RecipientFormModal.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import { languageName } from '$lib/utils/languages.js';
	import { onDestroy, onMount } from 'svelte';
	import Note from '$lib/components/Note.svelte';
	import DynamicLabel from '$lib/components/DynamicLabel.svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { page } from '$app/stores';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import { BiMap } from '$lib/utils/maps';
	import Headline from '$lib/components/Headline.svelte';
	import Breadcrumb from '$lib/components/Breadcrumb.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import { AppStateService } from '$lib/service/appState';
	import Modal from '$lib/components/Modal.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import TextFieldSearchSelect from '$lib/components/TextFieldSearchSelect.svelte';
	import { newTableParams } from '$lib/service/tableParams';
	import { getPaginatedChunkWithParams } from '$lib/service/paginationChunk';
	import { parseCSVToRecipients } from '$lib/utils/csv';
	import CheckboxField from '$lib/components/CheckboxField.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import Button from '$lib/components/Button.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import FileField from '$lib/components/FileField.svelte';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import { goto } from '$app/navigation';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';

	// services
	const appStateService = AppStateService.instance;

	// local state
	let contextCompanyID = $state('');
	// display names for the dynamic group filter fields
	const filterFieldLabels = {
		position: 'Position',
		department: 'Department',
		city: 'City',
		country: 'Country',
		misc: 'Miscellaneous',
		language: 'Language'
	};

	// bindings
	let groupValues = $state({
		id: null,
		name: null,
		companyID: null,
		isDynamic: false,
		filterField: null,
		filterValue: null,
		deletingAt: null,
		deleteFailure: ''
	});
	let recipientSearch = $state('');
	let searchOptions = $state.raw([]);
	let searchMap = new BiMap({});
	let addRecipientForm = $state(null);
	let mapToSelectableRecipients = new BiMap({});
	let selectedAddRecipients = $state.raw([]);
	let selectedAddRecipientsPaginatedChunk = $state.raw([]);
	let allAddRecipientsInGroup = [];

	let importForm = $state(null);
	let importError = $state('');
	// replaced whole, never changed in place, so no deep proxy over a large import
	let importRecipients = $state.raw([]);
	let importFormValues = $state({
		ignoreOverwriteEmptyFields: true
	});
	let csvSkippedRows = $state.raw([]);
	// the first line of each chosen file that is not UTF-8, sent with the import
	let csvNotUTF8 = [];
	// set when the server refused the chosen files as not UTF-8, the next file
	// chosen starts the list again so the fixed file replaces the refused rows
	let csvNotUTF8Refused = false;
	let importResult = $state.raw(null);
	let isImportResultModalVisible = $state(false);
	const tableImportParams = newTableParams({ sortBy: 'email' });
	let selectedRecipientsImportPaginatedChunk = $state.raw([]);
	let isImportModalVisible = $state(false);

	// create and update recipient
	let recipientModal;

	// local state
	let isAddRecipientModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(false);
	let addRecipientError = $state('');
	let recipients = $state.raw([]);
	const tableParams = newTableParams({ sortBy: 'email' });
	const tableURLParams = newTableURLParams();

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		email: null
	});

	// hooks
	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID;
		}
		loadGroup();
		refreshRecipients();
		tableURLParams.onChange(refreshRecipients);
		tableImportParams.onChange(refreshImportsPaginated);
		tableParams.onChange(refreshAddRecipientsPaginated);
		return () => {
			tableURLParams.unsubscribe();
			tableImportParams.unsubscribe();
			tableParams.unsubscribe();
		};
	});

	// component logic
	const loadGroup = async () => {
		let res;
		try {
			res = await api.recipient.getGroupByID($page.params.id);
			if (!res.success) {
				throw res.error;
			}
			groupValues.id = res.data.id;
			groupValues.name = res.data.name;
			groupValues.companyID = res.data.companyID;
			groupValues.isDynamic = res.data.isDynamic ?? false;
			groupValues.filterField = res.data.filterField ?? null;
			groupValues.filterValue = res.data.filterValue ?? null;
			groupValues.deletingAt = res.data.deletingAt ?? null;
			groupValues.deleteFailure = res.data.deleteFailure ?? '';
			loadFailing = false;
		} catch (err) {
			// a group the background delete removed is gone, back to the list
			if (groupValues.deletingAt && res?.statusCode === 404) {
				goto('/recipient/group/');
				return;
			}
			if (!loadFailing) {
				addToast('Failed to load group', 'Error');
			}
			loadFailing = true;
			console.error('failed to load group', err);
		}
	};

	// a group being deleted can not be changed, the page is read again until
	// the delete is done
	let loadFailing = false;
	let groupAttrs = $derived(
		groupValues.deletingAt
			? { disabled: true, title: 'The group is being deleted' }
			: globalButtonDisabledAttributes(groupValues, contextCompanyID)
	);
	const deletingRefreshEvery = 5000;
	let deletingTimer = null;
	let pageGone = false;
	const watchDeleting = (deleting) => {
		if (pageGone || !deleting) {
			clearTimeout(deletingTimer);
			deletingTimer = null;
			return;
		}
		if (deletingTimer) return;
		deletingTimer = setTimeout(async () => {
			await loadGroup();
			deletingTimer = null;
			watchDeleting(!!groupValues.deletingAt);
		}, deletingRefreshEvery);
	};
	$effect(() => {
		watchDeleting(!!groupValues.deletingAt);
	});
	onDestroy(() => {
		pageGone = true;
		clearTimeout(deletingTimer);
		deletingTimer = null;
	});

	const refreshRecipients = async () => {
		try {
			isTableLoading = true;
			const res = await api.recipient.getAllByGroupID($page.params.id, tableURLParams);
			if (!res.success) {
				throw res.error;
			}
			recipients = res.data.rows;
		} catch (err) {
			addToast('Failed to load recipients', 'Error');
			console.error('failed to load recipients', err);
		} finally {
			isTableLoading = false;
		}
	};

	const searchRecipients = async () => {
		try {
			const res = await api.recipient.getAll(
				{
					search: recipientSearch
				},
				contextCompanyID
			);
			if (!res.success) {
				throw res.error;
			}
			// filter out recipients that are already selected
			res.data.rows = res.data.rows.filter(
				(r) => !selectedAddRecipients.find((sr) => sr.id === r.id)
			);
			// TODO ! filter out recipients that are already in the group
			res.data.rows = res.data.rows.filter(
				(r) => !allAddRecipientsInGroup.find((sr) => sr.id === r.id)
			);

			/** @type {Record<string, string>} */
			const mapToOptionName = {};
			/** @type {Record<string, *>} */
			const mapToFullRecipient = {};
			searchOptions = res.data.rows.map((r) => {
				const key = `${r.firstName} (${r.email})`;
				mapToOptionName[r.id] = key;
				mapToFullRecipient[r.id] = r;
				return key;
			});
			if (searchOptions.length > 0) {
				searchMap = new BiMap(mapToOptionName);
				mapToSelectableRecipients = new BiMap(mapToFullRecipient);
			}
			return searchOptions;
		} catch (err) {
			addToast('Failed to load recipients', 'Error');
			console.error('failed to load recipients', err);
		}
	};

	/** @param {string} option */
	const onSelectAddRecipient = (option) => {
		const recipientID = searchMap.byValue(option);
		const recipient = mapToSelectableRecipients.byKey(recipientID);
		// if this recipient is already selected, do nothing
		if (
			selectedAddRecipients.find((r) => {
				return r.id === recipientID;
			})
		) {
			return;
		}
		selectedAddRecipients = [...selectedAddRecipients, recipient];
		refreshAddRecipientsPaginated();
	};

	const openDeleteAlert = async (recipient) => {
		isDeleteAlertVisible = true;
		deleteValues.id = recipient.id;
		deleteValues.email = recipient.email;
	};

	/** @param {string} id */
	const onClickDeselectAddRecipient = (id) => {
		selectedAddRecipients = selectedAddRecipients.filter((r) => r.id !== id);
		refreshAddRecipientsPaginated();
	};

	const onClickAddRecipients = async () => {
		try {
			isSubmitting = true;
			const res = await api.recipient.addToGroup(
				$page.params.id,
				selectedAddRecipients.map((r) => r.id)
			);
			if (!res.success) {
				addRecipientError = res.error;
				return;
			}
			addToast('Recipient added to group', 'Success');
			refreshRecipients();
			selectedAddRecipients = [];
			mapToSelectableRecipients = new BiMap({});
			closeAddRecipientModal();
		} catch (err) {
			addToast('Failed to add recipient to group', 'Error');
			console.error('failed to add recipient to group', err);
		} finally {
			isSubmitting = false;
		}
	};

	/** @param {string} id */
	const onClickRemoveRecipient = async (id) => {
		const action = api.recipient.removeFromGroup($page.params.id, [id]);
		action
			.then((res) => {
				if (res.success) {
					refreshRecipients();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to remove recipient from group', 'Error');
			});
		return action;
	};

	const refreshAddRecipientsPaginated = async () => {
		selectedAddRecipientsPaginatedChunk = getPaginatedChunkWithParams(selectedAddRecipients, {
			page: tableParams.currentPage,
			perPage: tableParams.perPage,
			search: tableParams.search,
			sortBy: tableParams.sortBy,
			sortOrder: tableParams.sortOrder
		});
	};

	const onClickImport = async () => {
		try {
			isSubmitting = true;
			const res = await api.recipient.importToGroup({
				recipients: importRecipients,
				groupID: $page.params.id,
				ignoreOverwriteEmptyFields: importFormValues.ignoreOverwriteEmptyFields,
				companyID: contextCompanyID,
				notUTF8: csvNotUTF8
			});
			if (!res.success) {
				importError = res.error;
				csvNotUTF8Refused = csvNotUTF8.length > 0 && String(res.error).includes('is not UTF-8');
				return;
			}

			// store import result for display
			importResult = res.data;

			// build summary message
			const summary = res.data.summary;
			let message = `Import complete: ${summary.success} succeeded (${summary.created} created, ${summary.updated} updated)`;
			if (summary.failed > 0) {
				message += `, ${summary.failed} failed`;
			}
			if (csvSkippedRows.length > 0) {
				message += `, ${csvSkippedRows.length} skipped in CSV`;
			}

			console.log(summary);
			addToast(
				'Import finished',
				summary.failed > 0 || csvSkippedRows.length > 0 ? 'Warning' : 'Success'
			);

			// show result modal
			closeImportModal();
			isImportResultModalVisible = true;
			refreshRecipients();
		} catch (err) {
			addToast('Failed to import recipients to group', 'Error');
			console.error('failed to import recipients to group', err);
		} finally {
			isSubmitting = false;
		}
	};

	/** @param {Event} event */
	const onHandleCSVFile = async (event) => {
		const target = /** @type {HTMLInputElement} */ (event.target);
		const files = target.files;
		if (csvNotUTF8Refused) {
			csvNotUTF8Refused = false;
			csvNotUTF8 = [];
			csvSkippedRows = [];
			importRecipients = [];
			importError = '';
		}
		try {
			for (let i = 0; i < files.length; i++) {
				const file = files[i];
				const result = await parseCSVToRecipients(file);
				if (result.notUTF8Line) {
					csvNotUTF8 = csvNotUTF8.concat([{ file: file.name, line: result.notUTF8Line }]);
				}

				// track skipped rows
				if (result.skipped && result.skipped.length > 0) {
					csvSkippedRows = csvSkippedRows.concat(result.skipped);
					console.info(`CSV import: ${result.skipped.length} rows skipped`, result.skipped);
				}

				importRecipients = importRecipients.concat(
					result.recipients.filter(
						(recipient) =>
							!importRecipients.some(
								(existingRecipient) => existingRecipient.email === recipient.email
							)
					)
				);
				refreshImportsPaginated();

				// show info about skipped rows
				if (result.skipped && result.skipped.length > 0) {
					const skippedMsg = result.skipped
						.slice(0, 3)
						.map((s) => `Line ${s.line}: ${s.reason}`)
						.join('\n');
					const remaining =
						result.skipped.length > 3 ? `\n... and ${result.skipped.length - 3} more` : '';
					importError = `CSV rows skipped:\n${skippedMsg}${remaining}\n\nReview the data below before importing.`;
				}
			}
		} catch (e) {
			importError = e;
			console.error('failed to import CSV file', e);
		}
		let ele = /** @type {HTMLInputElement} */ (document.querySelector('input[type=file]'));
		ele.value = null; // clear files from input field
	};

	const refreshImportsPaginated = async () => {
		selectedRecipientsImportPaginatedChunk = getPaginatedChunkWithParams(importRecipients, {
			page: tableImportParams.currentPage,
			perPage: tableImportParams.perPage,
			search: tableImportParams.search,
			sortBy: tableImportParams.sortBy,
			sortOrder: tableImportParams.sortOrder
		});
	};

	/** @param {string} email */
	const onClickRemoveImportRecipient = (email) => {
		importRecipients = importRecipients.filter((r) => r.email !== email);
		refreshImportsPaginated();
	};

	// a new recipient goes into this group, a returned string is shown in the form
	/** @param {string} id */
	const addCreatedToGroup = async (id) => {
		const res = await api.recipient.addToGroup($page.params.id, [id]);
		return res.success ? '' : res.error;
	};

	const openCreateRecipientModal = () => recipientModal.openCreate();

	/** @param {string} id */
	const openUpdateRecipientModal = (id) => recipientModal.openUpdate(id);

	/**
	 * @param {string} mode
	 * @param {object} values
	 */
	const onRecipientSaved = (mode, values) => {
		refreshRecipients();
		// a dynamic group holds the recipients whose field equals the group value
		if (
			mode === 'update' &&
			groupValues.isDynamic &&
			groupValues.filterField &&
			(values[groupValues.filterField] ?? '') !== (groupValues.filterValue ?? '')
		) {
			addToast('The recipient no longer matches this group and has left it', 'Warning');
		}
	};

	// the edit action follows the recipient scope, and nothing changes while the group is deleted
	const recipientAttrs = (recipient) =>
		groupValues.deletingAt
			? { disabled: true, title: 'The group is being deleted' }
			: globalButtonDisabledAttributes(recipient, contextCompanyID);

	const openAddRecipientsModal = () => {
		isAddRecipientModalVisible = true;
	};

	const closeAddRecipientModal = () => {
		isAddRecipientModalVisible = false;
		allAddRecipientsInGroup = [];
		selectedAddRecipients = [];
		selectedAddRecipientsPaginatedChunk = [];
		addRecipientForm.reset();
		addRecipientError = '';
	};

	const openImportModal = () => {
		csvSkippedRows = [];
		csvNotUTF8 = [];
		csvNotUTF8Refused = false;
		importError = '';
		importResult = null;
		isImportModalVisible = true;
	};

	const closeImportModal = () => {
		isImportModalVisible = false;
		importForm.reset();
		importError = '';
		importRecipients = [];
		selectedRecipientsImportPaginatedChunk = [];
		tableImportParams.reset();
	};
	// split on the last @ so on phones the domain moves to the second line as one piece
	/** @param {string} email */
	const emailParts = (email) => {
		const at = email.lastIndexOf('@');
		return at < 0 ? [email, ''] : [email.slice(0, at + 1), email.slice(at + 1)];
	};
</script>

<HeadTitle title={groupValues.name ? `Group ${groupValues.name}` : 'Group'} />
<main>
	<Breadcrumb
		crumbs={[{ label: 'Groups', href: '/recipient/group/' }, { label: groupValues.name ?? '' }]}
	/>
	<div class="flex flex-wrap items-center gap-x-3">
		<Headline docSlug="groups" preserveCase>{groupValues.name ?? 'Group'}</Headline>
		{#if groupValues.isDynamic}
			<DynamicLabel />
		{/if}
	</div>
	{#if groupValues.deletingAt}
		<Note id="group-deleting-note">
			{groupValues.deleteFailure
				? `The delete is waiting: ${groupValues.deleteFailure}. Remove it and the delete continues on its own.`
				: 'This group is being deleted in the background. It can not be changed meanwhile.'}
		</Note>
	{/if}
	{#if groupValues.isDynamic}
		<p class="text-sm text-gray-500 dark:text-gray-400 mt-2 mb-8">
			Recipients where
			<span class="font-medium text-gray-700 dark:text-gray-200"
				>{filterFieldLabels[groupValues.filterField] ?? groupValues.filterField}</span
			>
			equals
			<span class="font-mono text-xs bg-gray-200 dark:bg-gray-700 px-1 rounded"
				>{groupValues.filterField === 'language'
					? languageName(groupValues.filterValue)
					: groupValues.filterValue}</span
			>
			are included automatically.
		</p>
	{:else}
		<div
			class="grid grid-cols-2 gap-2 sm:flex sm:flex-wrap sm:gap-3 mt-6 mb-10 [&>button]:m-0 [&>button:first-child]:col-span-2"
		>
			<BigButton onclick={openCreateRecipientModal} {...groupAttrs}>New recipient</BigButton>
			<BigButton variant="secondary" onclick={openAddRecipientsModal} {...groupAttrs}
				>Add recipients</BigButton
			>
			<BigButton variant="secondary" onclick={openImportModal} {...groupAttrs}
				>Import from CSV</BigButton
			>
		</div>
	{/if}
	<Table
		reserveSelect
		columns={[
			{ column: 'Email', size: 'xlarge' },
			{ column: 'First name', size: 'small' },
			{ column: 'Last name', size: 'small' },
			{ column: 'Position', size: 'small' },
			{ column: 'Department', size: 'small' },
			{ column: 'Phone', size: 'small' },
			{ column: 'Extra identifier', title: 'Extra ID', size: 'small' },
			{ column: 'City', size: 'small' },
			{ column: 'Country', size: 'small' },
			{ column: 'Misc', size: 'small' },
			{ column: 'Language', size: 'small' }
		]}
		sortable={[
			'email',
			'first name',
			'last name',
			'phone',
			'extra identifier',
			'position',
			'department',
			'city',
			'country',
			'misc',
			'language'
		]}
		hasData={!!recipients.length}
		plural="recipients"
		pagination={tableURLParams}
		isGhost={isTableLoading}
	>
		{#each recipients as recipient}
			<TableRow
				dimmed={!!recipient.scimSoftDeletedAt}
				title={recipient.scimSoftDeletedAt
					? 'Disabled: deprovisioned in the identity provider. Excluded from campaigns and email delivery, pending removal.'
					: ''}
			>
				<TableCellLink href="/recipient/{recipient.id}" title={recipient.email} wrap>
					{#if recipient.email}
						{emailParts(recipient.email)[0]}<span class="max-sm:inline-block max-sm:max-w-full"
							>{emailParts(recipient.email)[1]}</span
						>
					{/if}
					{#if recipient.scimSoftDeletedAt}
						<StatusBadge tone="neutral" title="Disabled through SCIM" class="ml-2"
							>Disabled</StatusBadge
						>
					{/if}
				</TableCellLink>
				<TableCell value={recipient.firstName} />
				<TableCell value={recipient.lastName} />
				<TableCell value={recipient.position} />
				<TableCell value={recipient.department} />
				<TableCell value={recipient.phone} />
				<TableCell value={recipient.extraIdentifier} />
				<TableCell value={recipient.city} />
				<TableCell value={recipient.country} />
				<TableCell value={recipient.misc} />
				<TableCell value={recipient.language ? languageName(recipient.language) : ''} />
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableViewButton onclick={() => goto(`/recipient/${recipient.id}`)} />
						<TableUpdateButton
							onclick={() => openUpdateRecipientModal(recipient.id)}
							{...recipientAttrs(recipient)}
						/>
						{#if !groupValues.isDynamic}
							<TableDeleteButton
								name="Remove from group"
								onclick={() => openDeleteAlert(recipient)}
								{...groupAttrs}
							></TableDeleteButton>
						{/if}
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>

	<RecipientFormModal
		bind:this={recipientModal}
		companyID={contextCompanyID}
		createdText="Recipient created and added to group"
		afterCreate={addCreatedToGroup}
		onSaved={onRecipientSaved}
	/>
	<Modal
		headerText={'Add recipients'}
		width="xl"
		visible={isAddRecipientModalVisible}
		onClose={closeAddRecipientModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onClickAddRecipients} bind:bindTo={addRecipientForm} {isSubmitting}>
			<FormColumns>
				<!-- one stacked column: search on top, picked recipients below -->
				<FormColumn stretch>
					<TextFieldSearchSelect
						id="recipientSearch"
						width="full"
						placeholder={'Type to search'}
						onKeyUp={searchRecipients}
						onSelect={onSelectAddRecipient}
						options={searchOptions}
						bind:value={recipientSearch}>Recipients</TextFieldSearchSelect
					>
					<div class="mt-4 min-w-0">
						{#if selectedAddRecipients.length}
							<Table
								columns={['Email', 'First name', 'Last name', 'Department']}
								sortable={['Email', 'First name', 'Last name', 'Department']}
								hasData={!!selectedAddRecipients.length}
								plural="recipients"
								pagination={tableParams}
							>
								{#each selectedAddRecipientsPaginatedChunk as recipient}
									<TableRow>
										<TableCell value={recipient.email} />
										<TableCell value={recipient.firstName} />
										<TableCell value={recipient.lastName} />
										<TableCell value={recipient.department} />
										<TableCellEmpty />
										<TableCellAction>
											<TableDropDownEllipsis>
												<TableDeleteButton
													onclick={() => onClickDeselectAddRecipient(recipient.id)}
													{...globalButtonDisabledAttributes(recipient, contextCompanyID)}
												></TableDeleteButton>
											</TableDropDownEllipsis>
										</TableCellAction>
									</TableRow>
								{/each}
							</Table>
						{:else}
							<div
								class="w-full min-h-[6rem] flex items-center justify-center rounded-md border border-dashed border-gray-300 dark:border-gray-600 bg-pleasant-gray dark:bg-gray-900/40 px-4 py-6 text-center text-sm text-slate-600 dark:text-gray-300 transition-colors duration-200"
							>
								Search and pick recipients to add to this group.
							</div>
						{/if}
					</div>
				</FormColumn>
			</FormColumns>
			<FormError message={addRecipientError} />
			<FormFooter
				closeModal={closeAddRecipientModal}
				{isSubmitting}
				disabled={!selectedAddRecipients.length}
			/>
		</FormGrid>
	</Modal>
	<Modal
		headerText={'Import from CSV'}
		bind:visible={isImportModalVisible}
		onClose={closeImportModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onClickImport} bind:bindTo={importForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<div class="flex flex-col py-2 w-full sm:w-72">
						<FileField
							accept=".csv"
							toolTipText="Select a CSV file to import recipients"
							multiple={true}
							onchange={onHandleCSVFile}>Files</FileField
						>
						<CheckboxField
							toolTipText="Ignores empty fields in the CSV file on existing recipients"
							defaultValue={true}
							bind:value={importFormValues.ignoreOverwriteEmptyFields}
						>
							Append data
						</CheckboxField>
						<p class="-mt-1 text-xs text-slate-600 dark:text-gray-400">
							When ticked, empty cells in the file keep the current values of existing recipients.
						</p>
					</div>
				</FormColumn>
				<FormColumn overflowX={true}>
					{#if importRecipients.length}
						<Table
							columns={[
								{ column: 'Email', size: 'large' },
								{ column: 'First name', size: 'small' },
								{ column: 'Last name', size: 'small' },
								{ column: 'Phone', size: 'small' },
								{ column: 'Extra identifier', size: 'small' },
								{ column: 'Position', size: 'small' },
								{ column: 'Department', size: 'small' },
								{ column: 'City', size: 'small' },
								{ column: 'Country', size: 'small' },
								{ column: 'Misc', size: 'small' },
								{ column: 'Language', size: 'small' }
							]}
							sortable={[
								'email',
								'first name',
								'last name',
								'phone',
								'extra identifier',
								'position',
								'department',
								'city',
								'country',
								'misc',
								'language'
							]}
							hasData={!!importRecipients.length}
							plural="recipients"
							pagination={tableImportParams}
						>
							{#each selectedRecipientsImportPaginatedChunk as recipient}
								<TableRow>
									<TableCell value={recipient.email} />
									<TableCell value={recipient.firstName} />
									<TableCell value={recipient.lastName} />
									<TableCell value={recipient.phone} />
									<TableCell value={recipient.extraIdentifier} />
									<TableCell value={recipient.position} />
									<TableCell value={recipient.department} />
									<TableCell value={recipient.city} />
									<TableCell value={recipient.country} />
									<TableCell value={recipient.misc} />
									<TableCell value={recipient.language} />
									<TableCellEmpty />
									<TableCellAction>
										<TableDropDownEllipsis>
											<TableDeleteButton
												onclick={() => onClickRemoveImportRecipient(recipient.email)}
												{...globalButtonDisabledAttributes(recipient, contextCompanyID)}
											></TableDeleteButton>
										</TableDropDownEllipsis>
									</TableCellAction>
								</TableRow>
							{/each}
						</Table>
					{:else}
						<CsvColumnsHelp />
					{/if}
				</FormColumn>
			</FormColumns>
			<FormError message={importError} />
			<FormFooter
				closeModal={closeImportModal}
				{isSubmitting}
				disabled={!importRecipients.length}
			/>
		</FormGrid>
	</Modal>
	<DeleteAlert
		title="Remove from group"
		actionMessage="Remove from this group"
		permanent={false}
		list={['The recipient will only be removed from the group and not deleted']}
		name={deleteValues.email}
		onClick={() => onClickRemoveRecipient(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>

	{#if isImportResultModalVisible && importResult}
		<Modal headerText="Recipient Import Summary" bind:visible={isImportResultModalVisible}>
			<div class="p-6 max-h-[80vh] overflow-y-auto">
				<div class="space-y-6">
					<!-- Statistics Section -->
					<div class="grid grid-cols-1 gap-6">
						<div>
							<h3 class="font-semibold text-gray-900 dark:text-gray-100 mb-2">Recipients</h3>
							<ul class="space-y-1">
								<li>Total: {importResult.summary.total}</li>
								<li>Created: {importResult.summary.created}</li>
								<li>Updated: {importResult.summary.updated}</li>
								<li>Failed: {importResult.summary.failed}</li>
								{#if csvSkippedRows.length > 0}
									<li>Skipped in CSV: {csvSkippedRows.length}</li>
								{/if}
							</ul>
						</div>
					</div>

					<!-- Details Section -->
					<div class="border-t pt-6">
						<div class="space-y-4">
							{#if importResult.createdRecipients?.length > 0}
								<div
									class="bg-gray-50 dark:bg-gray-800 rounded-lg border border-gray-200 dark:border-gray-700"
								>
									<details class="group">
										<summary
											class="cursor-pointer p-4 font-semibold text-base text-pc-darkblue dark:text-white hover:bg-gray-100 dark:hover:bg-gray-700/50 rounded-lg transition-colors list-none flex items-center gap-2"
										>
											<svg
												class="w-4 h-4 transition-transform group-open:rotate-90"
												fill="none"
												stroke="currentColor"
												viewBox="0 0 24 24"
											>
												<path
													stroke-linecap="round"
													stroke-linejoin="round"
													stroke-width="2"
													d="M9 5l7 7-7 7"
												/>
											</svg>
											<span>Created ({importResult.createdRecipients.length})</span>
										</summary>
										<div class="px-4 pb-4">
											<div class="space-y-1">
												{#each importResult.createdRecipients as recipient}
													<div
														class="flex items-center justify-between py-2 px-3 rounded hover:bg-white dark:hover:bg-gray-700/50 transition-colors"
													>
														<span
															class="text-sm text-gray-900 dark:text-gray-100 font-medium truncate flex-1"
														>
															{recipient.email}
														</span>
														{#if recipient.firstName || recipient.lastName}
															<span
																class="text-sm text-gray-500 dark:text-gray-400 ml-4 whitespace-nowrap"
															>
																{recipient.firstName || ''}
																{recipient.lastName || ''}
															</span>
														{/if}
													</div>
												{/each}
											</div>
										</div>
									</details>
								</div>
							{/if}

							{#if importResult.updatedRecipients?.length > 0}
								<div
									class="bg-gray-50 dark:bg-gray-800 rounded-lg border border-gray-200 dark:border-gray-700"
								>
									<details class="group">
										<summary
											class="cursor-pointer p-4 font-semibold text-base text-pc-darkblue dark:text-white hover:bg-gray-100 dark:hover:bg-gray-700/50 rounded-lg transition-colors list-none flex items-center gap-2"
										>
											<svg
												class="w-4 h-4 transition-transform group-open:rotate-90"
												fill="none"
												stroke="currentColor"
												viewBox="0 0 24 24"
											>
												<path
													stroke-linecap="round"
													stroke-linejoin="round"
													stroke-width="2"
													d="M9 5l7 7-7 7"
												/>
											</svg>
											<span>Updated ({importResult.updatedRecipients.length})</span>
										</summary>
										<div class="px-4 pb-4">
											<div class="space-y-1">
												{#each importResult.updatedRecipients as recipient}
													<div
														class="flex items-center justify-between py-2 px-3 rounded hover:bg-white dark:hover:bg-gray-700/50 transition-colors"
													>
														<span
															class="text-sm text-gray-900 dark:text-gray-100 font-medium truncate flex-1"
														>
															{recipient.email}
														</span>
														{#if recipient.firstName || recipient.lastName}
															<span
																class="text-sm text-gray-500 dark:text-gray-400 ml-4 whitespace-nowrap"
															>
																{recipient.firstName || ''}
																{recipient.lastName || ''}
															</span>
														{/if}
													</div>
												{/each}
											</div>
										</div>
									</details>
								</div>
							{/if}

							{#if csvSkippedRows.length > 0}
								<div
									class="bg-gray-50 dark:bg-gray-800 rounded-lg border border-gray-200 dark:border-gray-700"
								>
									<details class="group">
										<summary
											class="cursor-pointer p-4 font-semibold text-base text-pc-darkblue dark:text-white hover:bg-gray-100 dark:hover:bg-gray-700/50 rounded-lg transition-colors list-none flex items-center gap-2"
										>
											<svg
												class="w-4 h-4 transition-transform group-open:rotate-90"
												fill="none"
												stroke="currentColor"
												viewBox="0 0 24 24"
											>
												<path
													stroke-linecap="round"
													stroke-linejoin="round"
													stroke-width="2"
													d="M9 5l7 7-7 7"
												/>
											</svg>
											<span>Skipped in CSV ({csvSkippedRows.length})</span>
										</summary>
										<div class="px-4 pb-4">
											<p class="text-sm text-gray-500 dark:text-gray-400 mb-3">
												These rows were skipped during CSV parsing (before import)
											</p>
											<div class="space-y-1">
												{#each csvSkippedRows as skip}
													<div
														class="flex items-center justify-between py-2 px-3 rounded hover:bg-white dark:hover:bg-gray-700/50 transition-colors"
													>
														<span
															class="text-sm text-gray-900 dark:text-gray-100 font-medium truncate flex-1"
														>
															Line {skip.line}: {skip.reason}
															{#if skip.row?.email}
																<span class="text-gray-500 dark:text-gray-400 ml-2"
																	>({skip.row.email})</span
																>
															{/if}
														</span>
													</div>
												{/each}
											</div>
										</div>
									</details>
								</div>
							{/if}

							{#if importResult.failures?.length > 0}
								<div
									class="bg-gray-50 dark:bg-gray-800 rounded-lg border border-gray-200 dark:border-gray-700"
								>
									<details class="group">
										<summary
											class="cursor-pointer p-4 font-semibold text-base text-pc-darkblue dark:text-white hover:bg-gray-100 dark:hover:bg-gray-700/50 rounded-lg transition-colors list-none flex items-center gap-2"
										>
											<svg
												class="w-4 h-4 transition-transform group-open:rotate-90"
												fill="none"
												stroke="currentColor"
												viewBox="0 0 24 24"
											>
												<path
													stroke-linecap="round"
													stroke-linejoin="round"
													stroke-width="2"
													d="M9 5l7 7-7 7"
												/>
											</svg>
											<span>Import Errors ({importResult.failures.length})</span>
										</summary>
										<div class="px-4 pb-4">
											<p class="text-sm text-gray-500 dark:text-gray-400 mb-3">
												These recipients failed to import (backend errors)
											</p>
											<div class="space-y-1">
												{#each importResult.failures as err}
													<div
														class="flex items-center justify-between py-2 px-3 rounded hover:bg-white dark:hover:bg-gray-700/50 transition-colors"
													>
														<span
															class="text-sm text-gray-900 dark:text-gray-100 font-medium truncate flex-1"
														>
															{err.email}: {err.reason}
														</span>
													</div>
												{/each}
											</div>
										</div>
									</details>
								</div>
							{/if}
						</div>
					</div>

					<div class="mt-4 flex justify-end">
						<Button onclick={() => (isImportResultModalVisible = false)}>Close</Button>
					</div>
				</div>
			</div>
		</Modal>
	{/if}
</main>
