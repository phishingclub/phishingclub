<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import { page } from '$app/stores';
	import { api } from '$lib/api/apiProxy.js';
	import { onMount } from 'svelte';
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
	import FormSection from '$lib/components/form/FormSection.svelte';
	import PasswordField from '$lib/components/PasswordField.svelte';
	import TextareaField from '$lib/components/TextareaField.svelte';
	import { AppStateService } from '$lib/service/appState';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import InstalledResourceBadge from '$lib/components/InstalledResourceBadge.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import FieldLabel from '$lib/components/form/FieldLabel.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import TableCellCheckbox from '$lib/components/table/TableCellCheckbox.svelte';
	import BulkActionBar from '$lib/components/table/BulkActionBar.svelte';
	import {
		createTableSelection,
		headerSelectionState,
		runBulkDelete
	} from '$lib/service/tableSelection.js';
	import TableCellScope from '$lib/components/table/TableCellScope.svelte';

	// services
	const appStateService = AppStateService.instance;

	// data
	let form = $state(null);
	let headerForm = $state(null);
	let testForm = $state(null);
	let formValues = $state({
		id: null,
		name: null,
		host: null,
		port: null,
		username: null,
		password: null,
		ignoreCertErrors: null,
		helo: null,
		publicSendingIPs: ''
	});
	// the Advanced section starts closed unless the configuration uses it
	let showAdvancedOptions = $state(false);
	let headerFormValues = $state({
		id: null,
		key: null,
		value: null
	});
	let testFormValues = $state({
		mailFrom: null,
		email: null
	});
	let configurations = $state.raw([]);
	let configurationsHasNextPage = $state(false);

	// multi select
	const selection = createTableSelection();
	let isBulkDeleteAlertVisible = $state(false);
	const isRowDisabled = (c) => globalButtonDisabledAttributes(c, contextCompanyID).disabled;
	let selectablePageIds = $derived(
		configurations
			.filter((c) => !globalButtonDisabledAttributes(c, contextCompanyID).disabled)
			.map((c) => c.id)
	);
	let headerState = $derived(headerSelectionState($selection, selectablePageIds));
	let showMultiSelect = $derived(configurations.length > 0);
	const onClickBulkDelete = async () => {
		await runBulkDelete({
			ids: [...$selection],
			deleteFn: api.smtpConfiguration.delete,
			noun: 'configuration'
		});
		await refreshConfigurations();
		return { success: true };
	};
	let headers = $state.raw([]);
	let formError = $state('');
	let headerError = $state('');
	let testError = $state('');
	let contextCompanyID = $state(null);
	const tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let isHeaderModalVisible = $state(false);
	let isTestModalVisible = $state(false);
	let isConfigTableLoading = $state(false);
	let isSubmitting = $state(false);
	let modalMode = $state(null);
		let isDeleteAlertVisible = $state(false);
	// phones show each header as one key and value cell so the value stays visible
	let isPhone = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	let modalText = $derived(getModalText('configuration', modalMode));

	// hooks
	onMount(() => {
		if (appStateService.getContext()) {
			contextCompanyID = appStateService.getContext().companyID;
		}
		const phoneQuery = window.matchMedia('(max-width: 639.98px)');
		const onPhoneChange = () => (isPhone = phoneQuery.matches);
		onPhoneChange();
		phoneQuery.addEventListener('change', onPhoneChange);
		refreshConfigurations();
		tableURLParams.onChange(refreshConfigurations);

		(async () => {
			const editID = $page.url.searchParams.get('edit');
			if (editID) {
				await openUpdateModal(editID);
			}
		})();

		return () => {
			phoneQuery.removeEventListener('change', onPhoneChange);
			tableURLParams.unsubscribe();
		};
	});

	// component logic
	const refreshConfigurations = async () => {
		try {
			isConfigTableLoading = true;
			selection.clear();
			const data = await getConfigurations();
			configurations = data.rows;
			configurationsHasNextPage = data.hasNextPage;
		} catch (e) {
			addToast('Failed to get SMTP configurations', 'Error');
			console.error(e);
		} finally {
			isConfigTableLoading = false;
		}
	};

	/**
	 * Gets a company by ID
	 * @param {string} id
	 */
	const getConfiguration = async (id) => {
		try {
			showIsLoading();
			const res = await api.smtpConfiguration.getByID(id);
			if (res.success) {
				return res.data;
			} else {
				throw res.error;
			}
		} catch (e) {
			addToast('Failed to get SMTP configuration', 'Error');
			console.error('failed to get SMTP configuration', e);
		} finally {
			hideIsLoading();
		}
	};

	const getConfigurations = async () => {
		try {
			const res = await api.smtpConfiguration.getAll(tableURLParams, contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to get SMTP configurations', 'Error');
			console.error('failed to get SMTP configurations', e);
		}
		return [];
	};

	const onClickSubmit = async () => {
		try {
			isSubmitting = true;
			if (modalMode === 'create' || modalMode === 'copy') {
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
		formError = '';
		try {
			const port = parseInt(formValues.port);
			const res = await api.smtpConfiguration.create({
				name: formValues.name,
				host: formValues.host,
				port: port,
				username: formValues.username,
				password: formValues.password,
				ignoreCertErrors: formValues.ignoreCertErrors,
				helo: formValues.helo,
				publicSendingIPs: formValues.publicSendingIPs ?? '',
				companyID: contextCompanyID
			});
			if (!res.success) {
				formError = res.error;
				return;
			}
			addToast('Created SMTP configuration', 'Success');
			closeModal();
		} catch (err) {
			addToast('Failed to create SMTP configuration', 'Error');
			console.error('failed to create SMTP configuration:', err);
		}
		refreshConfigurations();
	};

	const update = async () => {
		formError = '';
		try {
			const port = parseInt(formValues.port);
			const res = await api.smtpConfiguration.update({
				id: formValues.id,
				name: formValues.name,
				host: formValues.host,
				port: port,
				username: formValues.username,
				password: formValues.password,
				ignoreCertErrors: formValues.ignoreCertErrors,
				helo: formValues.helo,
				publicSendingIPs: formValues.publicSendingIPs ?? '',
				companyID: formValues.companyID
			});
			if (res.success) {
				addToast('Updated SMTP configuration', 'Success');
				closeModal();
			} else {
				formError = res.error;
			}
		} catch (e) {
			addToast('Failed to update SMTP configuration', 'Error');
			console.error('failed to update SMTP configuration', e);
		}
		refreshConfigurations();
	};

	const openDeleteAlert = async (conf) => {
		isDeleteAlertVisible = true;
		deleteValues.id = conf.id;
		deleteValues.name = conf.name;
	};

	/**
	 * Deletes a SMTP configuration
	 * @param {string} id
	 */
	const onClickDelete = async (id) => {
		const action = api.smtpConfiguration.delete(id);

		action
			.then((res) => {
				if (res.success) {
					refreshConfigurations();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete smtp configuration', e);
			});
		return action;
	};

	const onClickCreateHeader = async () => {
		headerError = '';
		try {
			isSubmitting = true;
			const res = await api.smtpConfiguration.addHeader(
				headerFormValues.id,
				headerFormValues.key,
				headerFormValues.value
			);
			if (res.success) {
				addToast('Created SMTP header', 'Success');
				headerForm.reset();
				// quick hack to refresh the modal
				openHeaderModal(headerFormValues.id);
				refreshConfigurations();
				return;
			}
			headerError = res.error;
		} catch (e) {
			addToast('Failed to create SMTP header', 'Error');
			console.error('failed to create header for smtp configuration', e);
		} finally {
			isSubmitting = false;
		}
	};

	/**
	 * Deletes a header
	 * @param {string} id   smtp configuration id
	 * @param {string} headerID  header id
	 */
	const onClickDeleteHeader = async (id, headerID) => {
		const action = api.smtpConfiguration.deleteHeader(id, headerID);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
				refreshConfigurations();
				openHeaderModal(headerFormValues.id);
			})
			.catch((e) => {
				console.error('failed to delete header for smtp configuration', e);
			});

		return action;
	};

	const openCreateModal = () => {
		modalMode = 'create';
		showAdvancedOptions = false;
		isModalVisible = true;
	};

	const closeModal = () => {
		formError = '';
		form.reset();
		formValues.publicSendingIPs = '';
		showAdvancedOptions = false;
		isModalVisible = false;
	};

	/**
	 * Opens the update modal
	 * @param {string} id
	 */
	const openUpdateModal = async (id) => {
		modalMode = 'update';
		try {
			showIsLoading();
			const conf = await getConfiguration(id);
			assignConfiguration(conf);
			const r = globalButtonDisabledAttributes(conf, contextCompanyID);
			if (r.disabled) {
				hideIsLoading();
				return;
			}
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to get SMTP configuration', 'Error');
			console.error('failed to get SMTP configuration', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'copy';
		try {
			showIsLoading();
			const conf = await getConfiguration(id);
			assignConfiguration(conf);
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to get SMTP configuration', 'Error');
			console.error('failed to get SMTP configuration', e);
		} finally {
			hideIsLoading();
		}
	};

	const assignConfiguration = (configuration) => {
		formValues = {
			id: configuration.id,
			name: configuration.name,
			host: configuration.host,
			port: configuration.port,
			username: configuration.username,
			password: configuration.password,
			ignoreCertErrors: configuration.ignoreCertErrors,
			helo: configuration.helo,
			publicSendingIPs: configuration.publicSendingIPs ?? ''
		};
		showAdvancedOptions = !!formValues.publicSendingIPs;
	};

	const onClickSubmitTestModal = async () => {
		testError = '';
		try {
			isSubmitting = true;
			const res = await api.smtpConfiguration.sendTestEmail(testFormValues.id, {
				email: testFormValues.email,
				mailFrom: testFormValues.mailFrom
			});
			if (!res.success) {
				testError = res.error;
				return;
			}
			addToast('Test email sent', 'Success');
		} catch (e) {
			addToast('Failed to send test email', 'Error');
			console.error('failed to send test email', e);
		} finally {
			isSubmitting = false;
		}
	};

	const onClickShowTestModal = (id) => {
		isTestModalVisible = true;
		testFormValues.id = id;
	};

	const closeTestModal = () => {
		isTestModalVisible = false;
		testFormValues.id = null;
		testFormValues.email = '';
		testError = '';
	};

	/**
	 * Opens the header modal
	 * @param {string} id
	 */
	const openHeaderModal = async (id) => {
		try {
			showIsLoading();
			const conf = await getConfiguration(id);
			headers = conf.headers;
			isHeaderModalVisible = true;
			headerFormValues.id = id;
		} catch (e) {
			addToast('Failed to open header modal', 'Error');
			console.error('failed to open header modal', e);
		} finally {
			hideIsLoading();
		}
	};

	const closeHeaderModal = () => {
		headerForm.reset();
		headerError = '';
		headerFormValues.id = null;
		isHeaderModalVisible = false;
	};

	// texts leave out programs in the modes that hide them
	let showPrograms = $derived(showsSimulation($displayMode));
</script>

<HeadTitle title="SMTP configurations" />
<main>
	<Headline docSlug="smtp-configurations">SMTP Configurations</Headline>
	<BigButton onclick={openCreateModal}>New configuration</BigButton>
	<BulkActionBar
		count={$selection.size}
		noun="configuration"
		ondelete={() => (isBulkDeleteAlertVisible = true)}
		onclear={() => selection.clear()}
	/>
	<Table
		selectable
		{headerState}
		ontoggleAll={(state) => selection.setPageSelection(selectablePageIds, state)}
		columns={[
			{ column: 'Name' },
			{ column: 'Host' },
			{ column: 'Port', size: 'small' },
			{ column: 'Username', size: 'medium' },
			...(contextCompanyID ? [{ column: 'Scope', size: 'small' }] : [])
		]}
		sortable={['Name', 'Host', 'Port', 'Username', ...(contextCompanyID ? ['scope'] : [])]}
		hasData={!!configurations.length}
		hasNextPage={configurationsHasNextPage}
		plural="SMTP configurations"
		pagination={tableURLParams}
		isGhost={isConfigTableLoading}
	>
		{#each configurations as conf}
			<TableRow>
				{#if showMultiSelect}
					<TableCellCheckbox
						checked={$selection.has(conf.id)}
						disabled={isRowDisabled(conf)}
						onchange={() => selection.toggle(conf.id)}
					/>
				{/if}
				<TableCell wrap>
					<button
						onclick={() => {
							openUpdateModal(conf.id);
						}}
						{...globalButtonDisabledAttributes(conf, contextCompanyID)}
						title={conf.name}
						class="block w-full py-1 text-left"
					>
						{conf.name}
					</button>
				</TableCell>
				<TableCell value={conf.host} />
				<TableCell value={conf.port} />
				<TableCell value={conf.username} />
				{#if contextCompanyID}
					<TableCellScope companyID={conf.companyID} />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableUpdateButton
							onclick={() => openUpdateModal(conf.id)}
							{...globalButtonDisabledAttributes(conf, contextCompanyID)}
						/>
						<TableCopyButton
							title={'Copy'}
							onclick={() => openCopyModal(conf.id)}
							{...globalButtonDisabledAttributes(conf, contextCompanyID)}
						/>
						<TableUpdateButton
							name={'Update headers'}
							onclick={() => openHeaderModal(conf.id)}
							{...globalButtonDisabledAttributes(conf, contextCompanyID)}
						/>
						<TableViewButton name="Send test" onclick={() => onClickShowTestModal(conf.id)} />
						<TableDeleteButton
							onclick={() => openDeleteAlert(conf)}
							{...globalButtonDisabledAttributes(conf, contextCompanyID)}
						></TableDeleteButton>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>

	<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		<div class="max-w-full sm:max-w-[40rem]">
			<FormGrid onsubmit={onClickSubmit} bind:bindTo={form} {isSubmitting}>
				<FormColumns>
					<FormColumn>
						<div class="flex flex-col w-full sm:w-[26rem]">
							{#if modalMode === 'update'}
								<InstalledResourceBadge
									resourceType="smtp"
									resourceId={formValues.id}
									variant="notice"
								/>
							{/if}
							<FormSection title="Basic Configuration" css="pt-4">
								<div>
									<TextField
										width="full"
										required
										minLength={1}
										maxLength={127}
										bind:value={formValues.name}
										placeholder="Example Mailer">Name</TextField
									>
									<TextField
										width="full"
										required
										minLength={1}
										maxLength={255}
										bind:value={formValues.host}
										placeholder="smtp.example.test">Host</TextField
									>
									<TextField
										width="small"
										required
										type="number"
										min={1}
										max={65535}
										bind:value={formValues.port}
										placeholder="587">Port</TextField
									>
									<TextField
										width="full"
										minLength={0}
										maxLength={255}
										bind:value={formValues.helo}
										placeholder="mail.example.test"
										optional={true}
										toolTipText="Hostname sent in the SMTP HELO/EHLO greeting. Leave empty to use the server's own hostname."
										>HELO/EHLO Hostname</TextField
									>
								</div>
							</FormSection>

							<FormSection title="Authentication">
								<div>
									<TextField
										width="full"
										minLength={1}
										maxLength={255}
										bind:value={formValues.username}
										placeholder="mail-user"
										optional={true}>Username</TextField
									>
									<PasswordField
										width="full"
										minLength={1}
										maxLength={255}
										bind:value={formValues.password}
										optional={true}>Password</PasswordField
									>
								</div>
							</FormSection>

							<FormSection title="Security Settings">
								<div>
									<SelectSquare
										label="TLS Certificate Validation"
										options={[
											{ value: true, label: 'Ignore TLS Errors' },
											{ value: false, label: 'Validate Certificates' }
										]}
										bind:value={formValues.ignoreCertErrors}
									/>
									{#if formValues.ignoreCertErrors !== true && formValues.ignoreCertErrors !== false}
										<p class="-mt-1 text-xs text-gray-500 dark:text-gray-400">
											Pick Ignore TLS Errors or Validate Certificates.
										</p>
									{/if}
								</div>
							</FormSection>

							{#if !showAdvancedOptions}
								<div class="mb-6">
									<button
										type="button"
										class="pc-focus inline-flex items-center gap-1 rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
										aria-expanded={false}
										onclick={() => (showAdvancedOptions = true)}
									>
										Show advanced options
										<svg
											class="w-4 h-4"
											fill="none"
											stroke="currentColor"
											viewBox="0 0 24 24"
											aria-hidden="true"
											><path
												stroke-linecap="round"
												stroke-linejoin="round"
												stroke-width="2"
												d="M19 9l-7 7-7-7"
											/></svg
										>
									</button>
								</div>
							{:else}
								<FormSection title="Advanced">
									<div>
										<TextareaField
											fullWidth
											optional
											maxLength={1024}
											bind:value={formValues.publicSendingIPs}
											placeholder={'203.0.113.10\n198.51.100.0/24'}
											toolTipText="One IPv4 or IPv6 address or CIDR range per line, at most 10."
											>Public Sending IPs</TextareaField
										>
										<p class="-mt-1 text-xs text-gray-500 dark:text-gray-400">
											The public IPs your mail leaves from. Used only to fill in allow listing
											information, never for sending.
										</p>
									</div>
								</FormSection>
							{/if}
						</div>
					</FormColumn>
				</FormColumns>
				<FormError message={formError} />
				<FormFooter {closeModal} {isSubmitting} />
			</FormGrid>
		</div>
	</Modal>
	<!-- TEST MODAL -->
	<Modal
		headerText={'SMTP test'}
		visible={isTestModalVisible}
		onClose={closeTestModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onClickSubmitTestModal} bind:bindTo={testForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<TextField bind:value={testFormValues.mailFrom} placeholder="sender@example.com"
						>Mail From</TextField
					>
				</FormColumn>
				<FormColumn>
					<TextField bind:value={testFormValues.email} placeholder="receiver@example.com"
						>Email</TextField
					>
				</FormColumn>
			</FormColumns>
			<FormError message={testError} />
			<FormFooter closeModal={closeTestModal} {isSubmitting} okText="Send email" />
		</FormGrid>
	</Modal>
	<DeleteAlert
		name={deleteValues.name}
		list={[
			'Templates using this SMTP configuration will become unusable',
			'Scheduled or active campaigns using this SMTP configuration will be closed',
			...(showPrograms ? ['Programs stop sending templates that use this SMTP configuration'] : [])
		]}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
	<DeleteAlert
		title="Delete configurations"
		name={`${$selection.size} configuration${$selection.size === 1 ? '' : 's'}`}
		list={[
			'Templates using these SMTP configurations will become unusable',
			'Scheduled or active campaigns using these SMTP configurations will be closed',
			...(showPrograms ? ['Programs stop sending templates that use these SMTP configurations'] : [])
		]}
		onClick={onClickBulkDelete}
		confirm
		bind:isVisible={isBulkDeleteAlertVisible}
	></DeleteAlert>
	<!-- HEADER MODAL -->
	<Modal
		headerText={'SMTP headers'}
		visible={isHeaderModalVisible}
		onClose={closeHeaderModal}
		{isSubmitting}
		width="xl"
	>
		<FormGrid onsubmit={onClickCreateHeader} bind:bindTo={headerForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<TextField
						bind:value={headerFormValues.key}
						placeholder="X-Mailer"
						toolTipText="Mail header without trailing :">Key</TextField
					>
					<TextField bind:value={headerFormValues.value} placeholder="Phishing.Club"
						>Value</TextField
					>
				</FormColumn>
				<FormColumn stretch>
					<!-- same top offset as the TextField labels in the left column -->
					<div class="pt-2"><FieldLabel>Added headers</FieldLabel></div>
					<Table
						columns={isPhone
							? [{ column: 'Header' }]
							: [
									{ column: 'Key', size: 'medium' },
									{ column: 'Value', size: 'medium' }
								]}
						hasData={!!headers.length}
						plural="headers"
					>
						{#each headers as header}
							<TableRow>
								{#if isPhone}
									<TableCell>
										<div title="{header.key}: {header.value}">
											<div class="truncate font-medium">{header.key}</div>
											<div class="truncate text-xs text-slate-500 dark:text-gray-400">
												{header.value}
											</div>
										</div>
									</TableCell>
								{:else}
									<TableCell value={header.key} />
									<TableCell value={header.value} />
								{/if}
								<TableCellEmpty />
								<TableCellAction>
									<TableDropDownEllipsis>
										<TableDeleteButton
											onclick={() => onClickDeleteHeader(headerFormValues.id, header.id)}
										/>
									</TableDropDownEllipsis>
								</TableCellAction>
							</TableRow>
						{/each}
					</Table>
				</FormColumn>
			</FormColumns>
			<FormError message={headerError} />
			<FormFooter
				closeText="Close"
				okText="Add header"
				closeModal={closeHeaderModal}
				{isSubmitting}
			/>
		</FormGrid>
	</Modal>
	<!-- /HEADER MODAL -->
</main>
