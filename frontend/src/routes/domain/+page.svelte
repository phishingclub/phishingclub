<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import { page } from '$app/stores';
	import { api } from '$lib/api/apiProxy.js';
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import { AppStateService } from '$lib/service/appState';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import ProxySvgIcon from '$lib/components/ProxySvgIcon.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import InstalledResourceBadge from '$lib/components/InstalledResourceBadge.svelte';
	import TableCellCheck from '$lib/components/table/TableCellCheck.svelte';
	import TableCellScope from '$lib/components/table/TableCellScope.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormSection from '$lib/components/form/FormSection.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import { getModalText } from '$lib/utils/common';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import FileField from '$lib/components/FileField.svelte';
	import Editor from '$lib/components/editor/Editor.svelte';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TableDropDownButton from '$lib/components/table/TableDropDownButton.svelte';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import Note from '$lib/components/Note.svelte';

	// services
	const appStateService = AppStateService.instance;

	// data
	let form = $state.raw(null);
	let contentForm = $state.raw(null);
	let contentNotFoundForm = $state.raw(null);
	let formValues = $state({
		id: null,
		name: null,
		// 'regular' or 'portal'; proxy domains are made by a proxy
		type: 'regular',
		managedTLS: true, // managed TLS
		ownManagedTLS: false, // custom certificates
		selfSignedTLS: false, // self-signed certificates
		ownManagedTLSKey: null,
		ownManagedTLSPem: null,
		hostWebsite: true,
		pageContent: '', // default value
		pageNotFoundContent: '', // default value
		redirectURL: '',
		staticContent: ''
	});

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	let currentDomain = $state.raw(null); // store current domain for proxy info
	let isProxyDomain = $derived(currentDomain?.type === 'proxy');
	// a portal domain is a company portal login host: no website, redirect or proxy
	let isPortalForm = $derived(!isProxyDomain && formValues.type === 'portal');
	let contextCompanyID = $state(null);
	let domains = $state.raw([]);
	let domainsHasNextPage = $state(true);
	let modalError = $state('');
	let isSubmitting = $state(false);
	let updateContentError = $state('');
	let tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let isUpdateContentModalVisible = $state(false);
	let isUpdateNotFoundModalVisible = $state(false);
	let isCopyContentModalVisible = $state(false);
	let isDomainTableLoading = $state(false);

	// @type {null|'create'|'update'}
	let modalMode = $state(null);
	let modalText = $derived(getModalText('domain', modalMode));

	/** @type {HTMLInputElement|null} */
	let managedTLSInputElement = null;
	/** @type {HTMLInputElement|null} */
	let ownManagedTLSInputElement = null;
	/** @type {HTMLInputElement|null} */
	let ownManagedTLSKeyElement = $state.raw(null);
	/** @type {HTMLInputElement|null} */
	let ownManagedPemKeyElement = $state.raw(null);

	// handle mutual exclusivity of TLS options, managed first, then self signed, then custom
	$effect.pre(() => {
		if (formValues.managedTLS) {
			formValues.ownManagedTLS = false;
			formValues.selfSignedTLS = false;
		}
		if (formValues.selfSignedTLS) {
			formValues.managedTLS = false;
			formValues.ownManagedTLS = false;
		}
		if (formValues.ownManagedTLS) {
			formValues.managedTLS = false;
			formValues.selfSignedTLS = false;
		}
	});

	// the company whose Portal tab opened a new portal domain, empty otherwise
	let returnCompanyID = $state('');

	// hooks
	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID;
		}
		refreshDomains();
		tableURLParams.onChange(refreshDomains);

		(async () => {
			const editID = $page.url.searchParams.get('edit');
			if (editID) {
				await openUpdateModal(editID);
			} else if ($page.url.searchParams.get('new') === 'portal') {
				// the company Portal tab links here and gets the user back after
				// save; only an id like value is kept, it becomes a path
				const from = $page.url.searchParams.get('company') ?? '';
				returnCompanyID = /^[0-9a-fA-F-]{36}$/.test(from) ? from : '';
				// the form opens once, a reload shows the domains
				const url = new URL($page.url);
				url.searchParams.delete('new');
				url.searchParams.delete('company');
				goto(url.pathname + url.search, { replaceState: true, noScroll: true, keepFocus: true });
				openCreateModal();
				formValues.type = 'portal';
			}
		})();

		return () => {
			tableURLParams.unsubscribe();
		};
	});

	const refreshDomains = async (showLoading = true) => {
		try {
			if (showLoading) {
				isDomainTableLoading = true;
			}
			const result = await getDomains();
			domains = result.rows;
			domainsHasNextPage = result.hasNextPage;
		} catch (e) {
			addToast('failed to load domains', 'Error');
			console.error('failed to load domains', e);
		} finally {
			if (showLoading) {
				isDomainTableLoading = false;
			}
		}
	};

	const getDomains = async () => {
		try {
			const res = await api.domain.getAllSubset(tableURLParams, contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load domains', 'Error');
			console.error('Failed to load domains', e);
		}
		return [];
	};

	/**
	 * Get a domain by id
	 * @param {string} id - The domain id
	 */
	const getDomain = async (id) => {
		try {
			const res = await api.domain.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load domain', 'Error');
			console.error('failed to load domain', e);
		}
		return null;
	};

	const onSubmitPageUpdate = async (event) => {
		const saveOnly = event?.saveOnly || false;
		try {
			isSubmitting = true;
			updateContentError = '';
			// clear site contents if not hosting a website or if proxy domain
			if (!formValues.hostWebsite || isProxyDomain) {
				formValues.pageContent = '';
				formValues.pageNotFoundContent = '';
			}
			// prepare complete update data
			let updateData;

			if (isProxyDomain) {
				// for proxy domains, only send TLS-related fields
				updateData = {
					id: formValues.id,
					managedTLS: formValues.managedTLS,
					ownManagedTLS: formValues.ownManagedTLS,
					selfSignedTLS: formValues.selfSignedTLS,
					ownManagedTLSKey: formValues.ownManagedTLSKey,
					ownManagedTLSPem: formValues.ownManagedTLSPem,
					companyID: contextCompanyID
				};
			} else {
				// for regular domains, send all fields
				updateData = {
					id: formValues.id,
					type: isProxyDomain ? 'proxy' : currentDomain?.type === 'portal' ? 'portal' : 'regular',
					proxyTargetDomain: formValues.proxyTargetDomain || '',
					managedTLS: formValues.managedTLS,
					ownManagedTLS: formValues.ownManagedTLS,
					selfSignedTLS: formValues.selfSignedTLS,
					ownManagedTLSKey: formValues.ownManagedTLSKey,
					ownManagedTLSPem: formValues.ownManagedTLSPem,
					hostWebsite: formValues.hostWebsite,
					pageContent: formValues.pageContent,
					pageNotFoundContent: formValues.pageNotFoundContent,
					redirectURL: formValues.redirectURL,
					companyID: contextCompanyID
				};
			}

			// @ts-ignore
			const res = await api.domain.update(updateData);
			if (!res.success) {
				updateContentError = res.error;
				return;
			}
			addToast(saveOnly ? 'Domain content saved' : 'Domain updated', 'Success');
			if (!saveOnly) {
				closeAllModals();
			}
			refreshDomains();
		} catch (e) {
			addToast(saveOnly ? 'Failed to save domain content' : 'Failed to update domain', 'Error');
			console.error('failed to update domain', e);
		} finally {
			isSubmitting = false;
		}
	};

	const onSubmit = async (event) => {
		try {
			// reset validate
			const saveOnly = event?.saveOnly || false;
			managedTLSInputElement?.setCustomValidity('');
			ownManagedTLSInputElement?.setCustomValidity('');
			ownManagedTLSKeyElement?.setCustomValidity('');
			ownManagedPemKeyElement?.setCustomValidity('');
			// validate custom - allow both to be disabled for external TLS termination
			if (formValues.ownManagedTLS && formValues.managedTLS) {
				modalError = 'Managed TLS and Custom Certificates can not both be enabled';
				return;
			}
			if (formValues.ownManagedTLS) {
				if (!formValues.ownManagedTLSKey) {
					modalError = 'Certificate .key and .pem is required';
					return;
				}

				if (!formValues.ownManagedTLSPem) {
					modalError = 'Certificate .key and .pem is required';
					return;
				}
			}
			// check / report validation
			if (!form.checkValidity()) {
				form.reportValidity();
				return;
			}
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
		modalError = '';
		try {
			// clear site contents if not hosting a website or if proxy domain
			if (!formValues.hostWebsite || isProxyDomain) {
				formValues.pageContent = '';
				formValues.pageNotFoundContent = '';
			}
			const isPortal = formValues.type === 'portal';
			const res = await api.domain.create({
				// host names are case insensitive and the server stores them lowercase
				name: (formValues.name || '').trim().toLowerCase(),
				type: isPortal ? 'portal' : 'regular',
				proxyTargetDomain: '',
				managedTLS: formValues.managedTLS,
				ownManagedTLS: formValues.ownManagedTLS,
				selfSignedTLS: formValues.selfSignedTLS,
				ownManagedTLSKey: formValues.ownManagedTLSKey,
				ownManagedTLSPem: formValues.ownManagedTLSPem,
				// a portal domain has no website or redirect
				hostWebsite: isPortal ? false : formValues.hostWebsite,
				pageContent: isPortal ? '' : formValues.pageContent,
				pageNotFoundContent: isPortal ? '' : formValues.pageNotFoundContent,
				redirectURL: isPortal ? '' : formValues.redirectURL,
				companyID: contextCompanyID
			});
			if (res.success) {
				modalError = '';
				addToast('Domain created', 'Success');
				const back = returnCompanyID;
				closeAllModals();
				if (isPortal && back) {
					// the Portal tab offers the new domain as login host when the
					// company has none
					const newHost = /^[0-9a-fA-F-]{36}$/.test(res.data?.id ?? '') ? res.data.id : '';
					goto(`/company/${back}${newHost ? `?newHost=${newHost}` : ''}#portal`);
					return;
				}
				refreshDomains();
				return;
			}
			modalError = res.error;
		} catch (err) {
			addToast('Failed to create domain', 'Error');
			console.error('failed to create domain:', err);
		}
	};

	const onClickUpdate = async (saveOnly = false) => {
		modalError = '';
		// clear site contents if not hosting a website or if proxy domain
		if (!formValues.hostWebsite || isProxyDomain) {
			formValues.pageContent = '';
			formValues.pageNotFoundContent = '';
		}
		try {
			// prepare complete update data
			let updateData;

			if (isProxyDomain) {
				// for proxy domains, only send TLS-related fields
				updateData = {
					id: formValues.id,
					managedTLS: formValues.managedTLS,
					ownManagedTLS: formValues.ownManagedTLS,
					selfSignedTLS: formValues.selfSignedTLS,
					ownManagedTLSKey: formValues.ownManagedTLSKey,
					ownManagedTLSPem: formValues.ownManagedTLSPem,
					companyID: contextCompanyID
				};
			} else {
				// for regular and portal domains, send all fields. A portal domain
				// has no website or redirect
				const isPortal = formValues.type === 'portal';
				updateData = {
					id: formValues.id,
					type: isPortal ? 'portal' : 'regular',
					proxyTargetDomain: '',
					managedTLS: formValues.managedTLS,
					ownManagedTLS: formValues.ownManagedTLS,
					selfSignedTLS: formValues.selfSignedTLS,
					ownManagedTLSKey: formValues.ownManagedTLSKey,
					ownManagedTLSPem: formValues.ownManagedTLSPem,
					hostWebsite: isPortal ? false : formValues.hostWebsite,
					pageContent: isPortal ? '' : formValues.pageContent,
					pageNotFoundContent: isPortal ? '' : formValues.pageNotFoundContent,
					redirectURL: isPortal ? '' : formValues.redirectURL,
					companyID: contextCompanyID
				};
			}

			// @ts-ignore
			const res = await api.domain.update(updateData);
			if (!res.success) {
				modalError = res.error;
				return;
			}
			modalError = '';
			addToast(saveOnly ? 'Domain saved' : 'Domain updated', 'Success');
			if (!saveOnly) {
				closeAllModals();
			}
			refreshDomains();
		} catch (e) {
			addToast(saveOnly ? 'Failed to save domain' : 'Failed to update domain', 'Error');
			console.error('failed to update domain', e);
		}
	};

	/**
	 * Goto the asset view of the domain
	 * @param {string} domain - The domain
	 */
	// how a domain gets its certificate, as the TLS form names it
	const tlsModeText = (domain) =>
		domain.ownManagedTLS
			? 'Custom'
			: domain.managedTLS
				? 'Managed'
				: domain.selfSignedTLS
					? 'Self signed'
					: 'None';

	const gotoDomainAssets = (domain) => {
		goto(`/asset/${domain}/`);
	};

	/**
	 * Delete a domain
	 * @param {string} id - The domain id
	 */
	const onClickDelete = async (id) => {
		const action = api.domain.delete(id);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
				refreshDomains();
			})
			.catch((e) => {
				console.error('failed to delete domain:', e);
			});
		return action;
	};

	const openCreateModal = () => {
		modalMode = 'create';
		isModalVisible = true;
	};

	/**
	 * Open the update content modal
	 * @param {string} id - The domain id
	 */
	const openUpdateModal = async (id) => {
		modalMode = 'update';
		showIsLoading();
		try {
			const domain = await getDomain(id);

			// prevent opening modal for proxy domains (except for TLS settings)
			if (domain.type === 'proxy') {
				// Allow opening for TLS settings only
			}

			formValues = {
				id: domain.id,
				name: domain.name,
				type: domain.type === 'portal' ? 'portal' : 'regular',
				managedTLS: domain.managedTLS,
				ownManagedTLS: domain.ownManagedTLS,
				selfSignedTLS: domain.selfSignedTLS,
				ownManagedTLSKey: domain.ownManagedTLSKey,
				ownManagedTLSPem: domain.ownManagedTLSPem,
				hostWebsite: domain.hostWebsite,
				pageContent: domain.pageContent,
				pageNotFoundContent: domain.pageNotFoundContent,
				redirectURL: domain.redirectURL,
				staticContent: domain.staticContent || ''
			};

			// Store domain object for proxy info display
			currentDomain = domain;

			const r = globalButtonDisabledAttributes(domain, contextCompanyID);
			if (r.disabled) {
				hideIsLoading();
				return;
			}
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to load domain', 'Error');
			console.error('failed to load domain', e);
		} finally {
			hideIsLoading();
		}
	};

	/**
	 * Open the update content modal
	 * @param {string} id - The domain id
	 */
	const openUpdateContentModal = async (id) => {
		modalMode = 'update';
		showIsLoading();

		try {
			const domain = await getDomain(id);

			// prevent opening modal for proxy domains
			if (domain.type === 'proxy') {
				addToast('Proxy domains cannot be edited - managed through proxy configuration', 'Error');
				hideIsLoading();
				return;
			}

			assignDomainValues(domain);
			isUpdateContentModalVisible = true;
		} catch (e) {
			addToast('Failed to load domain', 'Error');
			console.error('failed to get domain', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'update';
		showIsLoading();
		try {
			const domain = await getDomain(id);
			domain.id = null;
			assignDomainValues(domain);
			modalMode = 'copy';
			isCopyContentModalVisible = true;
		} catch (e) {
			addToast('Failed to load domain', 'Error');
			console.error('failed to load domain', e);
		} finally {
			hideIsLoading();
		}
	};

	const assignDomainValues = async (domain) => {
		formValues = {
			id: domain.id,
			name: domain.name,
			type: domain.type === 'portal' ? 'portal' : 'regular',
			managedTLS: domain.managedTLS,
			ownManagedTLS: domain.ownManagedTLS,
			selfSignedTLS: domain.selfSignedTLS,
			ownManagedTLSKey: null,
			ownManagedTLSPem: null,
			hostWebsite: domain.hostWebsite,
			pageContent: domain.pageContent,
			pageNotFoundContent: domain.pageNotFoundContent,
			redirectURL: domain.redirectURL,
			staticContent: domain.staticContent
		};
		// Store domain object for proxy info display
		currentDomain = domain;
	};

	const closeAllModals = () => {
		returnCompanyID = '';
		modalError = '';
		updateContentError = '';
		formValues.id = null;
		if (form) {
			form.reset();
		}
		if (contentForm) {
			contentForm.reset();
		}
		if (contentNotFoundForm) {
			contentNotFoundForm.reset();
		}
		// reset content
		formValues = {
			id: null,
			name: null,
			type: 'regular',
			managedTLS: true, // managed TLS
			ownManagedTLS: false, // custom certificates
			selfSignedTLS: false, // self-signed certificates
			ownManagedTLSKey: null,
			ownManagedTLSPem: null,
			hostWebsite: true,
			pageContent: '', // default value
			pageNotFoundContent: '', // default value
			redirectURL: '',
			staticContent: ''
		};
		currentDomain = null;

		isModalVisible = false;
		isUpdateContentModalVisible = false;
		isUpdateNotFoundModalVisible = false;
		isCopyContentModalVisible = false;
	};

	/**
	 * Open the update not found content modal
	 * @param {string} id - The domain id
	 */
	const openUpdateNotFoundContentModal = async (id) => {
		showIsLoading();
		try {
			const domain = await getDomain(id);

			// prevent opening modal for proxy domains
			if (domain.type === 'proxy') {
				addToast('Proxy domains cannot be edited - managed through proxy configuration', 'Error');
				hideIsLoading();
				return;
			}

			formValues = {
				id: domain.id,
				name: domain.name,
				type: domain.type === 'portal' ? 'portal' : 'regular',
				managedTLS: domain.managedTLS,
				ownManagedTLS: domain.ownManagedTLS,
				selfSignedTLS: domain.selfSignedTLS,
				ownManagedTLSKey: null,
				ownManagedTLSPem: null,
				hostWebsite: domain.hostWebsite,
				pageContent: domain.pageContent,
				pageNotFoundContent: domain.pageNotFoundContent,
				redirectURL: domain.redirectURL,
				staticContent: domain.staticContent
			};
			isUpdateNotFoundModalVisible = true;
		} catch (e) {
			addToast('Failed to load domain', 'Error');
			console.error('failed to get domain', e);
		} finally {
			hideIsLoading();
		}
	};

	const openDeleteAlert = async (domain) => {
		// prevent deletion of proxy domains
		if (domain.type === 'proxy') {
			addToast(
				'Proxy domains can only be deleted by deleting the associated proxy configuration',
				'Error'
			);
			return;
		}

		isDeleteAlertVisible = true;
		deleteValues.id = domain.id;
		deleteValues.name = domain.name;
	};

	/**
	 * @param {*} event
	 * @param {string} formValuesTarget
	 */
	const onSetFile = (event, formValuesTarget) => {
		// read file from event
		const file = event.target.files[0];
		const reader = new FileReader();
		reader.onload = (e) => {
			formValues[formValuesTarget] = e.target.result.toString();
		};
		reader.readAsText(file);
	};

	// texts leave out programs in the modes that hide them
	let showPrograms = $derived(showsSimulation($displayMode));
</script>

<HeadTitle title="Domains" />
<main>
	<Headline docSlug="domains">Domains</Headline>
	<BigButton onclick={openCreateModal}>New domain</BigButton>
	<Table
		reserveSelect
		columns={[
			{ column: 'Name', size: 'large' },
			{ column: 'Hosting Website', title: 'Hosting', size: 'small', alignText: 'center' },
			{ column: 'Redirects', size: 'small', alignText: 'center' },
			{ column: 'TLS', size: 'small', alignText: 'center' },
			{ column: 'Type', size: 'medium', alignText: 'center' },
			{ column: 'Target Domain', size: 'large' },
			...(contextCompanyID ? [{ column: 'Scope', size: 'small' }] : [])
		]}
		sortable={[
			'Name',
			'Hosting Website',
			'Redirects',
			'Type',
			...(contextCompanyID ? ['scope'] : [])
		]}
		hasData={!!domains.length}
		hasNextPage={domainsHasNextPage}
		plural="domains"
		pagination={tableURLParams}
		isGhost={isDomainTableLoading}
	>
		{#each domains as domain}
			<TableRow>
				<TableCell wrap>
					<button
						onclick={() => {
							openUpdateModal(domain.id);
						}}
						{...globalButtonDisabledAttributes(domain, contextCompanyID)}
						title={domain.name}
						class="block w-full py-1 text-left"
					>
						{domain.name}
					</button>
				</TableCell>
				{#if domain.type === 'portal'}
					<!-- a portal domain never hosts a website or redirects -->
					<TableCell alignText="center" />
					<TableCell alignText="center" />
				{:else}
					<TableCellCheck value={domain.hostWebsite} />
					<TableCellCheck value={!!domain.redirectURL} />
				{/if}
				<TableCell alignText="center" value={tlsModeText(domain)} />
				<TableCell alignText="center">
					{#if domain.type === 'proxy'}
						<span
							class="!flex items-center justify-center gap-1 text-gray-700 dark:text-gray-200"
							title="Proxy domain"
						>
							<ProxySvgIcon size="w-4 h-4" />
							Proxy
						</span>
					{:else if domain.type === 'portal'}
						<!-- the company that uses the login host, under the type -->
						<span class="!flex flex-col items-center leading-tight py-1">
							<span class="text-gray-700 dark:text-gray-200" title="Company portal login host"
								>Portal</span
							>
							{#if domain.portalCompanyID}
								<a
									class="pc-cell-link text-sm max-w-full truncate"
									href={`/company/${domain.portalCompanyID}#portal`}
									title="Login host of {domain.portalCompanyName}">{domain.portalCompanyName}</a
								>
							{:else if domain.portalShared}
								<a
									class="pc-cell-link text-sm max-w-full truncate"
									href="/settings/#portal"
									title="Set under Settings, Company Portal">Shared login host</a
								>
							{:else}
								<span
									class="text-sm text-gray-500 dark:text-gray-400"
									title="No company uses this login host">Not in use</span
								>
							{/if}
						</span>
					{:else}
						<span class="text-gray-500 dark:text-gray-400" title="Regular domain">Regular</span>
					{/if}
				</TableCell>
				<TableCell value={domain.type === 'proxy' ? domain.proxyTargetDomain : ''} />
				{#if contextCompanyID}
					<TableCellScope companyID={domain.companyID} />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableViewButton
							title={'View'}
							onclick={() => {
								window.open(`https://${domain.name}`, '_blank', 'noopener,noreferrer');
							}}
						/>
						<TableUpdateButton
							name={'Settings'}
							onclick={() => openUpdateModal(domain.id)}
							{...globalButtonDisabledAttributes(domain, contextCompanyID)}
						/>
						{#if domain.type === 'portal'}
							<TableUpdateButton
								name={'Update page'}
								disabled={true}
								title="A portal domain serves the company portal, not a page"
							/>
							<TableUpdateButton
								name={'Update 404 page'}
								disabled={true}
								title="A portal domain serves the company portal, not a page"
							/>
							<TableCopyButton title={'Copy'} onclick={() => openCopyModal(domain.id)} />
						{:else if domain.type !== 'proxy'}
							<TableUpdateButton
								name={'Update page'}
								onclick={() => openUpdateContentModal(domain.id)}
								{...globalButtonDisabledAttributes(domain, contextCompanyID)}
							/>
							<TableUpdateButton
								name={'Update 404 page'}
								onclick={() => openUpdateNotFoundContentModal(domain.id)}
								{...globalButtonDisabledAttributes(domain, contextCompanyID)}
							/>
							<TableCopyButton title={'Copy'} onclick={() => openCopyModal(domain.id)} />
						{:else}
							<TableUpdateButton
								name={'Update page'}
								disabled={true}
								title="Proxy domains can only be edited through proxy configuration"
							/>
							<TableUpdateButton
								name={'Update 404 page'}
								disabled={true}
								title="Proxy domains can only be edited through proxy configuration"
							/>
							<TableCopyButton disabled={true} title="Proxy domains cannot be copied" />
						{/if}
						<TableDropDownButton
							name={'Assets'}
							disabled={domain.type === 'portal'}
							title={domain.type === 'portal' ? 'A portal domain has no assets' : ''}
							onclick={() => gotoDomainAssets(domain.name)}
						/>
						{#if domain.type !== 'proxy'}
							<TableDeleteButton
								onclick={() => openDeleteAlert(domain)}
								{...globalButtonDisabledAttributes(domain, contextCompanyID)}
							></TableDeleteButton>
						{:else}
							<TableDeleteButton
								disabled={true}
								title="Proxy domains can only be deleted by deleting the proxy"
							></TableDeleteButton>
						{/if}
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>

	<Modal
		headerText={modalText}
		visible={isModalVisible || isCopyContentModalVisible}
		onClose={closeAllModals}
		{isSubmitting}
	>
		{#if modalMode === 'update'}
			<InstalledResourceBadge resourceType="domain" resourceId={formValues.id} variant="notice" />
		{/if}
		<FormGrid novalidate onsubmit={onSubmit} bind:bindTo={form} {isSubmitting} {modalMode}>
			<FormColumns>
				<FormColumn>
					<FormSection title="Domain information" css="sm:w-[21rem]">
						<TextField
							minLength={3}
							maxLength={255}
							required
							width="full"
							readonly={modalMode === 'update'}
							bind:value={formValues.name}
							placeholder="example.com">Domain</TextField
						>

						{#if !isProxyDomain}
							<SelectSquare
								label="Type"
								options={[
									{ value: 'regular', label: 'Regular' },
									{ value: 'portal', label: 'Portal' }
								]}
								toolTipText="A portal domain is the login host of a company portal, picked on the company Portal tab. It serves no website, redirect or campaign."
								bind:value={formValues.type}
							/>
						{/if}

						{#if isPortalForm}
							<Note class="mb-2" id="domain-portal-note">
								Use a dedicated domain that no campaign, proxy or website uses.
							</Note>
						{:else if !isProxyDomain}
							<SelectSquare
								label="Website Hosting"
								options={[
									{ value: true, label: 'Host Website' },
									{ value: false, label: 'Redirect Only' }
								]}
								bind:value={formValues.hostWebsite}
							/>

							{#if !formValues.hostWebsite}
								<TextField
									bind:value={formValues.redirectURL}
									optional
									type="url"
									width="full"
									minLength={8}
									maxLength={1024}
									placeholder="https://example.com"
									toolTipText="Visitors to the domain are redirected here, except for landing pages and assets"
									>Redirect URL</TextField
								>
							{/if}
						{/if}
					</FormSection>

					<FormSection title="TLS configuration" css="sm:w-[21rem]">
						<SelectSquare
							label="Managed TLS"
							options={[
								{ value: true, label: 'Enable' },
								{ value: false, label: 'Disable' }
							]}
							bind:value={formValues.managedTLS}
							toolTipText="Certificates issued and renewed by a public certificate authority"
						/>

						<SelectSquare
							label="Self Signed Certificates"
							options={[
								{ value: true, label: 'Enable' },
								{ value: false, label: 'Disable' }
							]}
							bind:value={formValues.selfSignedTLS}
							toolTipText="Generate self signed certificates for TLS"
						/>

						<SelectSquare
							label="Custom Certificates"
							options={[
								{ value: true, label: 'Enable' },
								{ value: false, label: 'Disable' }
							]}
							bind:value={formValues.ownManagedTLS}
							toolTipText="Upload your own certificate and key for TLS"
						/>

						{#if formValues.ownManagedTLS}
							<div class="space-y-1">
								<FileField
									id="domain-cert-key"
									bind:bindTo={ownManagedTLSKeyElement}
									name="certKey"
									accept=".key"
									onchange={(e) => onSetFile(e, 'ownManagedTLSKey')}>Private key (.key)</FileField
								>
								<FileField
									id="domain-cert-pem"
									bind:bindTo={ownManagedPemKeyElement}
									name="certPem"
									accept=".pem,.crt"
									onchange={(e) => onSetFile(e, 'ownManagedTLSPem')}
									>Certificate (.pem, .crt)</FileField
								>
							</div>
						{/if}
					</FormSection>

					<FormError message={modalError} />
				</FormColumn>
			</FormColumns>
			<FormFooter {isSubmitting} closeModal={closeAllModals} />
		</FormGrid>
	</Modal>
	<!-- Domain Content Editor -->
	{#if isUpdateContentModalVisible}
		<Modal
			headerText={'Domain content'}
			description={formValues.name}
			bind:visible={isUpdateContentModalVisible}
			onClose={closeAllModals}
			{isSubmitting}
		>
			<FormGrid
				onsubmit={onSubmitPageUpdate}
				bind:bindTo={contentForm}
				{isSubmitting}
				modalMode="update"
			>
				<Editor
					contentType="domain"
					baseURL={formValues.name}
					bind:value={formValues.pageContent}
				/>
				<FormError message={updateContentError} />
				<FormFooter closeModal={closeAllModals} {isSubmitting} />
			</FormGrid>
		</Modal>
	{/if}
	<!-- Domain Not Found Editor -->
	<Modal
		headerText={'Domain not found content'}
		description={formValues.name}
		bind:visible={isUpdateNotFoundModalVisible}
		onClose={closeAllModals}
		{isSubmitting}
	>
		<FormGrid
			onsubmit={onSubmitPageUpdate}
			bind:bindTo={contentNotFoundForm}
			{isSubmitting}
			modalMode="update"
		>
			<Editor
				contentType="domain"
				baseURL={formValues.name}
				bind:value={formValues.pageNotFoundContent}
			/>
			<FormError message={updateContentError} />
			<FormFooter closeModal={closeAllModals} {isSubmitting} />
		</FormGrid>
	</Modal>
	<!-- /Domain Not Found Editor -->
	<DeleteAlert
		list={[
			'All assets will be deleted',
			'Templates using this domain will become unusable',
			'Scheduled or active campaigns using this domain will be closed',
			...(showPrograms ? ['Programs stop sending templates that use this domain'] : [])
		]}
		name={deleteValues.name}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
</main>
