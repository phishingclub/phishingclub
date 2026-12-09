<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import { page } from '$app/stores';
	import { api } from '$lib/api/apiProxy.js';
	import { onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import { AppStateService } from '$lib/service/appState';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableCellScope from '$lib/components/table/TableCellScope.svelte';
	import CheckboxField from '$lib/components/CheckboxField.svelte';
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
	import TableCellCheck from '$lib/components/table/TableCellCheck.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import Editor from '$lib/components/editor/Editor.svelte';
	import { fetchAllRows } from '$lib/utils/api-utils';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';
	import TextFieldSearchSelect from '$lib/components/TextFieldSearchSelect.svelte';
	import { BiMap } from '$lib/utils/maps';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TableDropDownButton from '$lib/components/table/TableDropDownButton.svelte';
	import TableCellCheckbox from '$lib/components/table/TableCellCheckbox.svelte';
	import BulkActionBar from '$lib/components/table/BulkActionBar.svelte';
	import {
		createTableSelection,
		headerSelectionState,
		runBulkDelete
	} from '$lib/service/tableSelection.js';

	// services
	const appStateService = AppStateService.instance;

	// data
	let contextCompanyID = $state(null);
	let form = $state.raw(null);
	let sendTestForm = $state.raw(null);

	let formValues = $state({
		id: null,
		name: null,
		content: null,
		mailEnvelopeFrom: null,
		mailHeaderFrom: null,
		mailHeaderSubject: null,
		addTrackingPixel: false,
		attachments: []
	});
	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});
	let smtpMap = $state.raw(new BiMap({}));
	let domainMap = $state.raw(new BiMap({}));
	let selectedTestSMTPValue = $state(null);
	let selectedTestEmailID = null;
	let selectedTestDomainID = $state(null);
	// recipient is searched on demand instead of preloading every recipient
	let recipientSearch = $state('');
	let recipientSearchOptions = $state([]);
	let recipientSearchMap = $state.raw(new BiMap({}));
	let selectedTestRecipientID = null;
	let modalError = $state('');
	let sendTestModalError = $state('');
	let emails = $state.raw([]);
	let emailsHasNextPage = $state(true);

	// multi select
	const selection = createTableSelection();
	let isBulkDeleteAlertVisible = $state(false);
	const isRowDisabled = (e) => globalButtonDisabledAttributes(e, contextCompanyID).disabled;
	let selectablePageIds = $derived(
		emails
			.filter((e) => !globalButtonDisabledAttributes(e, contextCompanyID).disabled)
			.map((e) => e.id)
	);
	let headerState = $derived(headerSelectionState($selection, selectablePageIds));
	let showMultiSelect = $derived(emails.length > 0);
	const onClickBulkDelete = async () => {
		await runBulkDelete({ ids: [...$selection], deleteFn: api.email.delete, noun: 'email' });
		await refreshEmails();
		return { success: true };
	};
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
		const res = await loadOwnTags('email', rows, contextCompanyID);
		// a newer list may have loaded meanwhile
		if (seq !== ownTagSeq) return;
		ownTags = res.tags;
		ownTagNames = res.names;
	};
	$effect(() => {
		const rows = emails;
		untrack(() => refreshOwnTags(rows));
	});
	let tagOptions = $derived(
		mergeTagOptions(tagOptionsFor($installedResources, 'email'), ownTagNames, tagFilter)
	);
	// the tags in the form of the entity being created or edited
	let formTags = $state([]);
	// false while the tags of the edited entity are not read, they are then
	// neither edited nor saved
	let formTagsReady = $state(true);
	const formTagLoader = newFormTagLoader('email');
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
			refreshEmails();
		}
	};
	let isModalVisible = $state(false);
	let isSendTestModalVisible = $state(false);
	let isTableLoading = $state(false);
	// @type {null|'create'|'update'}
	let modalMode = $state(null);
	let modalText = $derived(getModalText('email', modalMode));
	let isSubmitting = $state(false);

	// hooks
	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID;
		}
		refreshEmails();
		tableURLParams.onChange(() => {
			tagFilter = readTagFilter();
			refreshEmails();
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
	const refreshEmails = async () => {
		try {
			isTableLoading = true;
			selection.clear();
			const res = await getEmails();
			emails = res.rows;
			emailsHasNextPage = res.hasNextPage;
		} catch (e) {
			addToast('Failed to load emails', 'Error');
			console.error('Failed to load emails', e);
		} finally {
			isTableLoading = false;
		}
	};

	const refreshDomains = async () => {
		const domains = await fetchAllRows((options) => {
			return api.domain.getAllSubsetWithoutProxies(options, contextCompanyID);
		});
		domainMap = BiMap.FromArrayOfObjects(domains);
	};

	const getEmails = async () => {
		try {
			const res = await api.email.getOverviews(tableURLParams, contextCompanyID, tagFilter);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load emails', 'Error');
			console.error('failed to get emails', e);
		}
	};

	const onSubmit = async (event) => {
		try {
			const saveOnly = event?.saveOnly || false;
			isSubmitting = true;
			if (modalMode === 'create' || modalMode === 'copy') {
				await onClickCreate();
				return;
			} else {
				await onClickUpdate(saveOnly);
				return;
			}
		} finally {
			isSubmitting = false;
		}
	};

	const onClickCreate = async () => {
		try {
			const res = await api.email.create({
				name: formValues.name,
				content: formValues.content,
				mailEnvelopeFrom: formValues.mailEnvelopeFrom,
				mailHeaderFrom: formValues.mailHeaderFrom,
				mailHeaderSubject: formValues.mailHeaderSubject,
				addTrackingPixel: formValues.addTrackingPixel,
				companyID: contextCompanyID
			});
			if (!res.success) {
				modalError = res.error;
				return;
			}
			// the entity exists now, a failed tag save is told on its own
			await saveOwnTags('email', res.data?.id, formTags);
			closeModal();
			addToast('Email created', 'Success');
			refreshEmails();
		} catch (err) {
			addToast('Failed to create email', 'Error');
			console.error('failed to create email:', err);
		}
	};

	const onClickUpdate = async (saveOnly = false) => {
		try {
			const res = await api.email.update({
				id: formValues.id,
				name: formValues.name,
				content: formValues.content,
				mailEnvelopeFrom: formValues.mailEnvelopeFrom,
				mailHeaderFrom: formValues.mailHeaderFrom,
				mailHeaderSubject: formValues.mailHeaderSubject,
				addTrackingPixel: formValues.addTrackingPixel
			});
			if (!res.success) {
				modalError = res.error;
				return;
			}
			modalError = '';
			// a failed tag save keeps the form open with the tags in it
			if (formTagsReady && !(await saveOwnTags('email', formValues.id, formTags))) {
				return;
			}
			addToast(saveOnly ? 'Email saved' : 'Email updated', 'Success');
			if (!saveOnly) {
				closeModal();
				// only refresh the table when actually closing the modal
				refreshEmails();
			}
		} catch (e) {
			addToast(saveOnly ? 'Failed to save email' : 'Failed to update email', 'Error');
			console.error('failed to update email', e);
		}
	};

	/** @param {string} id */
	const getEmail = async (id) => {
		try {
			const res = await api.email.getByID(id, contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load email', 'Error');
			console.error('failed to get email', e);
		}
	};

	/** @param {string} id */
	const gotoAttachments = (id) => {
		goto(`/email/${id}/attachments/`);
	};

	/** @param {string} id */
	const onClickDelete = async (id) => {
		const action = api.email.delete(id);
		action
			.then((res) => {
				if (res.success) {
					refreshEmails();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete email', e);
			});
		return action;
	};

	const openCreateModal = async () => {
		modalMode = 'create';
		resetFormTags();
		await refreshDomains();
		isModalVisible = true;
	};

	const closeModal = () => {
		modalError = '';
		resetFormTags();
		formValues = {
			id: null,
			name: null,
			content: null,
			mailEnvelopeFrom: null,
			mailHeaderFrom: null,
			mailHeaderSubject: null,
			addTrackingPixel: false,
			attachments: []
		};
		form.reset();
		isModalVisible = false;
	};

	/** @param {string} id */
	const openUpdateModal = async (id) => {
		modalMode = 'update';
		try {
			showIsLoading();
			await refreshDomains();
			const page = await getEmail(id);
			const r = globalButtonDisabledAttributes(page, contextCompanyID);
			if (r.disabled) {
				hideIsLoading();
				return;
			}
			isModalVisible = true;
			assignEmail(page);
		} catch (e) {
			addToast('Failed to load email', 'Error');
			console.error('failed to get email', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'copy';
		try {
			showIsLoading();
			const email = await getEmail(id);
			isModalVisible = true;
			assignEmail(email);
		} catch (e) {
			addToast('Failed to load email', 'Error');
			console.error('failed to get email', e);
		} finally {
			hideIsLoading();
		}
	};

	const assignEmail = (email) => {
		formValues.id = email.id;
		loadFormTags(email.id);
		formValues.name = email.name;
		formValues.content = email.content;
		formValues.mailEnvelopeFrom = email.mailEnvelopeFrom;
		formValues.mailHeaderFrom = email.mailHeaderFrom;
		formValues.mailHeaderSubject = email.mailHeaderSubject;
		formValues.addTrackingPixel = email.addTrackingPixel;
		formValues.attachments = email.attachments || [];
	};

	const openSendTestModal = async (id) => {
		try {
			showIsLoading();
			const smtps = await fetchAllRows(async (options) => {
				return api.smtpConfiguration.getAll(options, contextCompanyID);
			});
			await refreshDomains();
			smtpMap = BiMap.FromArrayOfObjects(smtps);
			// reset recipient search state for a fresh modal
			recipientSearch = '';
			recipientSearchOptions = [];
			recipientSearchMap = new BiMap({});
			selectedTestRecipientID = null;
			selectedTestEmailID = id;
			isSendTestModalVisible = true;
		} catch (e) {
			addToast('Failed to get data', 'Error');
		} finally {
			hideIsLoading();
		}
	};

	// searchRecipients queries the backend for recipients matching the typed text
	// so we never load the whole recipient set into the browser
	const searchRecipients = async () => {
		try {
			// typing a new search invalidates any previous pick until one is chosen again
			selectedTestRecipientID = null;
			const res = await api.recipient.getAll({ search: recipientSearch }, contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			/** @type {Record<string, string>} */
			const idToLabel = {};
			recipientSearchOptions = res.data.rows.map((r) => {
				const name = [r.firstName, r.lastName].filter(Boolean).join(' ');
				const label = name ? `${name} (${r.email})` : r.email;
				idToLabel[r.id] = label;
				return label;
			});
			recipientSearchMap = new BiMap(idToLabel);
			return recipientSearchOptions;
		} catch (err) {
			addToast('Failed to search recipients', 'Error');
			console.error('failed to search recipients', err);
		}
	};

	/** @param {string} option */
	const onSelectTestRecipient = (option) => {
		selectedTestRecipientID = recipientSearchMap.byValue(option);
		// keep the chosen recipient visible in the field, like the other selects
		recipientSearch = option;
	};

	const closeSendTestModal = () => {
		isSendTestModalVisible = false;
		selectedTestSMTPValue = null;
		selectedTestEmailID = null;
		recipientSearch = '';
		recipientSearchOptions = [];
		recipientSearchMap = new BiMap({});
		selectedTestRecipientID = null;
	};

	const openDeleteAlert = async (email) => {
		isDeleteAlertVisible = true;
		deleteValues.id = email.id;
		deleteValues.name = email.name;
	};

	const sendPreview = async () => {
		try {
			const smtpID = smtpMap.byValue(selectedTestSMTPValue);
			const recpID = selectedTestRecipientID;
			const domainID = domainMap.byValue(selectedTestDomainID);
			if (!recpID) {
				sendTestModalError = 'Please search for and select a recipient';
				return;
			}

			const res = await api.email.sendTest({
				id: selectedTestEmailID,
				smtpID: smtpID,
				recipientID: recpID,
				domainID: domainID
			});
			if (!res.success) {
				sendTestModalError = res.error;
				return;
			}
			closeSendTestModal();
			addToast('Email sent', 'Success');
			refreshEmails();
		} catch (err) {
			addToast('Failed to send test email', 'Error');
			console.error('failed to send test email:', err);
		}
	};

	// texts leave out programs in the modes that hide them
	let showPrograms = $derived(showsSimulation($displayMode));
</script>

<HeadTitle title="Emails" />
<main>
	<Headline docSlug="emails">Emails</Headline>
	<BigButton onclick={async () => await openCreateModal()}>New Email</BigButton>
	<BulkActionBar
		count={$selection.size}
		noun="email"
		ondelete={() => (isBulkDeleteAlertVisible = true)}
		onclear={() => selection.clear()}
	/>
	<Table
		selectable
		{headerState}
		ontoggleAll={(detail) => selection.setPageSelection(selectablePageIds, detail)}
		columns={[
			{ column: 'Name', size: 'large' },
			{ column: 'From', size: 'large' },
			{ column: 'Subject', size: 'large' },
			{ column: 'Tracking Pixel', title: 'Tracking', size: 'small', alignText: 'center' },
			...(contextCompanyID ? [{ column: 'Scope', size: 'small' }] : [])
		]}
		sortable={['Name', 'From', 'Subject', 'Tracking Pixel', ...(contextCompanyID ? ['scope'] : [])]}
		hasData={!!emails.length}
		hasNextPage={emailsHasNextPage}
		plural="emails"
		pagination={tableURLParams}
		isGhost={isTableLoading}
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
		{#each emails as email}
			<TableRow>
				{#if showMultiSelect}
					<TableCellCheckbox
						checked={$selection.has(email.id)}
						disabled={isRowDisabled(email)}
						onchange={() => selection.toggle(email.id)}
					/>
				{/if}
				<TableCell wrap>
					<button
						onclick={() => {
							openUpdateModal(email.id);
						}}
						{...globalButtonDisabledAttributes(email, contextCompanyID)}
						title={email.name}
						class="block w-full py-1 text-left"
					>
						{email.name}
					</button>
					<InstalledResourceBadge
						resourceType="email"
						resourceId={email.id}
						variant="tags"
						ownTags={ownTags[email.id]}
					/>
				</TableCell>
				<TableCell value={email.mailHeaderFrom} />
				<TableCell value={email.mailHeaderSubject} />
				<TableCellCheck value={email.addTrackingPixel} />
				{#if contextCompanyID}
					<TableCellScope companyID={email.companyID} />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableDropDownButton name="Attachments" onclick={() => gotoAttachments(email.id)} />
						<TableUpdateButton
							onclick={() => openUpdateModal(email.id)}
							{...globalButtonDisabledAttributes(email, contextCompanyID)}
						/>
						<TableCopyButton title={'Copy'} onclick={() => openCopyModal(email.id)} />
						<TableViewButton name="Send test" onclick={() => openSendTestModal(email.id)} />
						<TableDeleteButton
							onclick={() => openDeleteAlert(email)}
							{...globalButtonDisabledAttributes(email, contextCompanyID)}
						/>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>
	<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		{#if modalMode === 'update'}
			<InstalledResourceBadge resourceType="email" resourceId={formValues.id} variant="notice" />
		{/if}
		<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting} {modalMode}>
			<Editor
				contentType="email"
				{domainMap}
				bind:value={formValues.content}
				height="max(16rem, min(50vh, calc(100dvh - 34rem)))"
				attachments={formValues.attachments}
			>
				<div class="grid w-full grid-cols-1 items-start gap-x-6 md:grid-cols-2">
					<TextField
						minLength={1}
						maxLength={64}
						required
						width="full"
						bind:value={formValues.name}
						placeholder="Verify login information"
					>
						Name
					</TextField>
					<div>
						<TagField
							bind:value={formTags}
							options={tagOptions.map((o) => o.value)}
							resourceType="email"
							resourceId={modalMode === 'update' ? formValues.id : null}
							disabled={!formTagsReady}
						/>
					</div>
					<TextField
						required
						minLength={1}
						maxLength={255}
						width="full"
						bind:value={formValues.mailHeaderSubject}
						placeholder="Important: Verification required"
					>
						Subject
					</TextField>
					<TextField
						minLength={5}
						maxLength={254}
						type="email"
						required
						width="full"
						bind:value={formValues.mailEnvelopeFrom}
						placeholder="alice@example.test"
						toolTipText="Envelope sender address, for example a@example.test"
					>
						Envelope From
					</TextField>
					<TextField
						minLength={5}
						maxLength={254}
						required
						width="full"
						bind:value={formValues.mailHeaderFrom}
						placeholder="Alice <a@example.test>"
						toolTipText="From header shown to the recipient, for example Alice <a@example.test>"
					>
						From
					</TextField>
					<div class="md:col-span-2">
						<CheckboxField
							inline
							bind:value={formValues.addTrackingPixel}
							defaultValue={true}
							toolTipText="Adds a tracking pixel to the email">Add tracking pixel</CheckboxField
						>
					</div>
				</div>
			</Editor>
			<FormError message={modalError} />
			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<Modal
		headerText={'Send test'}
		visible={isSendTestModalVisible}
		onClose={closeSendTestModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={sendPreview} bind:bindTo={sendTestForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<TextFieldSelect
						required
						id="smtp"
						options={smtpMap.values()}
						bind:value={selectedTestSMTPValue}>Sender SMTP</TextFieldSelect
					>
				</FormColumn>
				<FormColumn>
					<TextFieldSelect
						required
						id="domainID"
						options={domainMap.values()}
						bind:value={selectedTestDomainID}>Domain</TextFieldSelect
					>
				</FormColumn>
				<FormColumn>
					<TextFieldSearchSelect
						id="recp"
						placeholder={'Type to search'}
						onKeyUp={searchRecipients}
						onSelect={onSelectTestRecipient}
						options={recipientSearchOptions}
						bind:value={recipientSearch}>Receiver</TextFieldSearchSelect
					>
				</FormColumn>
			</FormColumns>
			<FormError message={sendTestModalError} />
			<FormFooter okText={'Send test e-mail'} closeModal={closeSendTestModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<DeleteAlert
		list={[
			'Templates using this email will become unusable',
			...(showPrograms ? ['Programs stop sending templates that use this email'] : [])
		]}
		name={deleteValues.name}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
	<DeleteAlert
		title="Delete emails"
		list={[
			'Templates using these emails will become unusable',
			...(showPrograms ? ['Programs stop sending templates that use these emails'] : [])
		]}
		name={`${$selection.size} email${$selection.size === 1 ? '' : 's'}`}
		onClick={onClickBulkDelete}
		confirm
		bind:isVisible={isBulkDeleteAlertVisible}
	></DeleteAlert>
</main>
