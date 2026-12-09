<script>
	import Tag from '$lib/components/Tag.svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { page } from '$app/stores';
	import { onMount } from 'svelte';
	import { globalButtonDisabledAttributes } from '$lib/utils/form.js';
	import { openPreviewBytes } from '$lib/utils/safePreview.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import { addToast } from '$lib/store/toast';
	import FormError from '$lib/components/FormError.svelte';
	import { AppStateService } from '$lib/service/appState';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { fetchAllRows } from '$lib/utils/api-utils';
	import Modal from '$lib/components/Modal.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import { goto } from '$app/navigation';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableDropDownButton from '$lib/components/table/TableDropDownButton.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import FileField from '$lib/components/FileField.svelte';
	import SimpleCodeEditor from '$lib/components/editor/SimpleCodeEditor.svelte';
	import Editor from '$lib/components/editor/Editor.svelte';
	import { BiMap } from '$lib/utils/maps.js';
	import TableCellCheckbox from '$lib/components/table/TableCellCheckbox.svelte';
	import BulkActionBar from '$lib/components/table/BulkActionBar.svelte';
	import {
		createTableSelection,
		headerSelectionState,
		runBulkDelete
	} from '$lib/service/tableSelection.js';
	import { onClickCopy } from '$lib/utils/common.js';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import TextFieldMultiSelect from '$lib/components/TextFieldMultiSelect.svelte';

	// services
	const appStateService = AppStateService.instance;

	// data
	// the 'company' route shows the company asset folder, which is stored under
	// the shared directory keyed by the company assets slug
	const isCompanyFolder = $page.params.domain === 'company';
	let domainParts = $derived(($page.params.domain || '').split('.'));
	let domainContext =
		$page.params.domain === 'shared' || isCompanyFolder ? '' : $page.params.domain;
	// the company assets slug, fetched on mount for company folder view
	let companyAssetsKey = $state('');
	const pathTooltip = isCompanyFolder
		? 'Reference as {{.BaseURL}}/<key>/<path> in templates and emails.'
		: !domainContext
			? 'Web root relative path to the file(s) on any domain.'
			: 'Web root relative path to the file(s).';
	let contextCompanyID = $state('');
	let assets = $state.raw([]);
	let assetsHasNextPage = $state(true);

	// multi select
	const selection = createTableSelection();
	let isBulkDeleteAlertVisible = $state(false);
	const isRowDisabled = (a) => globalButtonDisabledAttributes(a, contextCompanyID).disabled;
	let selectablePageIds = $derived(
		assets
			.filter((a) => !globalButtonDisabledAttributes(a, contextCompanyID).disabled)
			.map((a) => a.id)
	);
	let headerState = $derived(headerSelectionState($selection, selectablePageIds));
	let showMultiSelect = $derived(assets.length > 0);
	const onClickBulkDelete = async () => {
		await runBulkDelete({ ids: [...$selection], deleteFn: api.asset.delete, noun: 'asset' });
		await refreshAssets();
		return { success: true };
	};

	const tableURLParams = newTableURLParams();
	let isModalVisible = $state(false);
	let modalError = $state('');
	let form = $state.raw(null);
	let formValues = $state({
		id: '',
		name: '',
		description: '',
		path: '',
		contentType: ''
	});
	// the type found from the file extension, shown as the content type placeholder
	let detectedContentType = $state('');

	// response headers modal
	let isHeaderModalVisible = $state(false);
	let headerForm = $state.raw(null);
	let headerError = $state('');
	let headers = $state.raw([]);
	let headerFormValues = $state({
		id: null,
		path: '',
		key: '',
		value: ''
	});

	// filters modal, picks the allow / deny lists of an asset
	const filteringOptions = [
		{ label: 'None', value: 'none', icon: '' },
		{ label: 'Allow', value: 'allow', icon: '' },
		{ label: 'Deny', value: 'deny', icon: '' }
	];
	let isFilterModalVisible = $state(false);
	let filterForm = $state.raw(null);
	let filterError = $state('');
	let filterAssetID = null;
	let filterAssetPath = $state('');
	let allowDenyType = $state('none');
	let allAllowDeny = [];
	let allowDenyMap = $state.raw(new BiMap({}));
	let selectedAllowDeny = $state([]);

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null,
		path: null
	});
	let modalMode = $state(null);
	let modalText = $derived(modalMode === 'create' ? 'New asset' : 'Update asset');
	let isSubmitting = $state(false);
	let isTableLoading = $state(false);
	let hoveredImageUrl = $state(null);
	let hoveredImageName = $state('');
	let popoverPosition = $state({ x: 0, y: 0 });
	let hideTimeout = null;

	// hooks
	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID ?? '';
		}
		// the company folder only exists within a company context
		if (isCompanyFolder && !contextCompanyID) {
			goto('/asset');
			return;
		}
		// if were have a domain context but are in
		refreshAssets();
		redirectIfWrongContext();
		loadDomainMap();
		tableURLParams.onChange(refreshAssets);
		return () => {
			tableURLParams.unsubscribe();
		};
	});

	const loadCompanyAssetsKey = async () => {
		try {
			const res = await api.company.getByID(contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			companyAssetsKey = res.data.assetsKey ?? '';
		} catch (e) {
			addToast('Failed to load company asset folder', 'Error');
			console.error('failed to load company assets key', e);
		}
	};

	/**
	 * Copy the template reference for a company folder asset
	 * @param {string} path
	 */
	const onClickCopyPath = (path) => {
		onClickCopy(`{{.BaseURL}}/${companyAssetsKey}/${path}`);
	};

	const redirectIfWrongContext = async () => {
		if (!domainContext || domainContext === 'shared') {
			return;
		}
		try {
			const res = await api.domain.getByName(domainContext);
			if (!res.success) {
				console.error('domain not found - unexpected error');
				return;
			}
			if (res.data.companyID && !contextCompanyID) {
				console.log(
					'redirecting to assets overview as the context does not match the current view'
				);
				addToast('Company domain assets can not be viewed in shared view', 'Error');
				goto('/asset');
			}
		} catch (e) {
			console.error('failed to get domain', e);
		}
	};

	// component logic
	const refreshAssets = async () => {
		try {
			isTableLoading = true;
			selection.clear();
			// load the company asset slug before assets render so the company
			// folder previews and copy paths resolve correctly
			if (isCompanyFolder && !companyAssetsKey) {
				await loadCompanyAssetsKey();
			}
			const res = await api.asset.getByDomain(domainContext, contextCompanyID, tableURLParams);
			if (!res.success) {
				throw res.error;
			}
			assets = res.data.rows ?? [];
			assetsHasNextPage = res.data.hasNextPage;
			// if global context but domain has a company relation, then we should redirect
		} catch (e) {
			addToast('Failed to get assets', 'Error');
			console.error('failed to get assets', e);
		} finally {
			isTableLoading = false;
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

	const update = async () => {
		try {
			// 1. name and description
			const res = await api.asset.update(
				formValues.id,
				formValues.name,
				formValues.description,
				formValues.contentType
			);
			if (!res.success) {
				modalError = res.error;
				throw res.error;
			}
			// 2. content, for a text file edited in the same modal. runs before the move
			// so the text check uses the current extension.
			if (editContentEditable) {
				const cr = await api.asset.saveContent(formValues.id, editContent.value);
				if (!cr.success) {
					modalError = cr.error;
					throw cr.error;
				}
			}
			// 3. rename / move, only when the path changed
			if (formValues.path && formValues.path !== editOriginalPath) {
				const mr = await api.asset.move(formValues.id, formValues.path);
				if (!mr.success) {
					modalError = mr.error;
					throw mr.error;
				}
			}
			addToast('Updated asset', 'Success');
			refreshAssets();
			closeModal();
		} catch (e) {
			addToast('Failed to update asset', 'Error');
			console.error('failed to update asset', e);
		}
	};

	const create = async () => {
		/** @type {HTMLInputElement} */
		let fileInput = document.querySelector('#asset-files');
		let formData = new FormData();
		for (let file of fileInput.files) {
			formData.append('files', file);
		}
		formData.append('name', formValues.name);
		formData.append('description', formValues.description);
		formData.append('path', formValues.path);
		if (domainContext) {
			formData.append('domain', domainContext);
		}
		if (contextCompanyID) {
			formData.append('companyID', contextCompanyID);
		}

		// Send the form data using fetch
		try {
			const res = await api.asset.upload(formData);
			if (!res.success) {
				modalError = res.error;
				return;
			}
			addToast('Uploaded asset', 'Success');
			refreshAssets();
			closeModal();
		} catch (e) {
			addToast('Failed to upload asset', 'Error');
			console.error('failed to upload asset', e);
		}
	};

	const closeModal = () => {
		modalError = '';
		isModalVisible = false;
		editContentEditable = false;
		editContent = { id: '', path: '', value: '', language: 'plaintext' };
		editIsHtml = false;
		form.reset();
	};

	const openCreateModal = async () => {
		modalMode = 'create';
		// start clean so a previously edited asset's path does not leak in
		formValues = { id: '', name: '', description: '', path: '', contentType: '' };
		detectedContentType = '';
		editContentEditable = false;
		editIsHtml = false;
		editOriginalPath = '';
		isModalVisible = true;
	};

	/**
	 * Open the edit modal: name and description, plus the content editor for a text file.
	 * @param {*} asset
	 */
	const onClickEdit = async (asset) => {
		modalMode = 'update';
		editContentEditable = false;
		editContent = { id: asset.id, path: asset.path, value: '', language: 'plaintext' };
		editIsHtml = /\.(html?|xhtml)$/i.test(asset.path);
		try {
			showIsLoading();
			const res = await api.asset.getByID(asset.id);
			if (!res.success) {
				addToast('Failed to get asset', 'Error');
				console.error('failed to get asset', res.error);
				return;
			}
			formValues.id = res.data.id;
			formValues.name = res.data.name;
			formValues.description = res.data.description;
			formValues.path = res.data.path;
			formValues.contentType = res.data.contentType ?? '';
			detectedContentType = res.data.detectedContentType ?? '';
			editOriginalPath = res.data.path;
			// for a text file, load its content so the same modal can edit it
			if (isTextEditable(asset.path)) {
				const cr = await api.asset.getContent(asset.id);
				if (cr.success && cr.data.editable) {
					editContentEditable = true;
					editContent.value = decodeBase64Utf8(cr.data.content);
					editContent.language = languageForPath(asset.path);
				}
			}
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to get asset', 'Error');
			console.error('failed to get asset', e);
		} finally {
			hideIsLoading();
		}
	};

	// text content editing, folded into the edit modal for text files
	let editContent = $state({ id: '', path: '', value: '', language: 'plaintext' });
	let editContentEditable = $state(false);
	// an HTML asset uses the same editor as a landing page, with its live domain
	// preview; other text files use a plain code editor
	let editIsHtml = $state(false);
	// domains for the editor's preview dropdown, same source as the page editor
	let domainMap = $state.raw(new BiMap({}));

	const loadDomainMap = async () => {
		try {
			const domains = await fetchAllRows((options) =>
				api.domain.getAllSubsetWithoutProxies(options, contextCompanyID)
			);
			domainMap = BiMap.FromArrayOfObjects(domains);
		} catch (e) {
			console.error('failed to load domains for preview', e);
		}
	};

	// the asset's path when the edit modal opened, to detect a rename / move on save
	let editOriginalPath = '';

	// replace file modal
	let isReplaceVisible = $state(false);
	let replaceValues = $state({ id: '', path: '' });
	let replaceError = $state('');
	let isReplacing = $state(false);
	let replaceForm = $state.raw(null);

	// extensions whose content can be edited as text, mirrors the backend
	const textEditableExtensions = [
		'.html',
		'.htm',
		'.xhtml',
		'.txt',
		'.css',
		'.js',
		'.mjs',
		'.json',
		'.xml',
		'.svg',
		'.md',
		'.csv',
		'.yml',
		'.yaml'
	];

	/**
	 * Check if a file can be edited as text based on its extension
	 * @param {string} path
	 */
	const isTextEditable = (path) => {
		if (!path) {
			return false;
		}
		const extension = path.toLowerCase().substring(path.lastIndexOf('.'));
		return textEditableExtensions.includes(extension);
	};

	/**
	 * Map a file extension to a Monaco language for syntax highlighting
	 * @param {string} path
	 */
	const languageForPath = (path) => {
		const extension = path.toLowerCase().substring(path.lastIndexOf('.'));
		switch (extension) {
			case '.html':
			case '.htm':
			case '.xhtml':
				return 'html';
			case '.css':
				return 'css';
			case '.js':
			case '.mjs':
				return 'javascript';
			case '.json':
				return 'json';
			case '.xml':
			case '.svg':
				return 'xml';
			case '.md':
				return 'markdown';
			case '.yml':
			case '.yaml':
				return 'yaml';
			default:
				return 'plaintext';
		}
	};

	/**
	 * Decode a base64 string of UTF-8 bytes into text
	 * @param {string} b64
	 */
	const decodeBase64Utf8 = (b64) => {
		const binary = atob(b64);
		const bytes = new Uint8Array(binary.length);
		for (let i = 0; i < binary.length; i++) {
			bytes[i] = binary.charCodeAt(i);
		}
		return new TextDecoder('utf-8').decode(bytes);
	};

	/**
	 * Open the replace file modal for an asset
	 * @param {*} asset
	 */
	const openReplaceModal = (asset) => {
		replaceValues = { id: asset.id, path: asset.path };
		replaceError = '';
		isReplaceVisible = true;
	};

	const submitReplace = async () => {
		try {
			isReplacing = true;
			/** @type {HTMLInputElement} */
			const fileInput = document.querySelector('#asset-replace-file');
			if (!fileInput || !fileInput.files || fileInput.files.length === 0) {
				replaceError = 'Select a file';
				return;
			}
			const formData = new FormData();
			formData.append('file', fileInput.files[0]);
			const res = await api.asset.replaceFile(replaceValues.id, formData);
			if (!res.success) {
				replaceError = res.error;
				return;
			}
			addToast('Replaced asset file', 'Success');
			isReplaceVisible = false;
			if (replaceForm) {
				replaceForm.reset();
			}
			refreshAssets();
		} catch (e) {
			addToast('Failed to replace asset file', 'Error');
			console.error('failed to replace asset file', e);
		} finally {
			isReplacing = false;
		}
	};

	/**
	 * Open the response headers modal for an asset
	 * @param {string} id
	 */
	const openHeaderModal = async (id) => {
		try {
			showIsLoading();
			const res = await api.asset.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			headers = res.data.headers ?? [];
			headerFormValues.id = id;
			headerFormValues.path = res.data.path;
			isHeaderModalVisible = true;
		} catch (e) {
			addToast('Failed to open response headers', 'Error');
			console.error('failed to open asset header modal', e);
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

	const onClickCreateHeader = async () => {
		headerError = '';
		try {
			isSubmitting = true;
			const res = await api.asset.addHeader(
				headerFormValues.id,
				headerFormValues.key,
				headerFormValues.value
			);
			if (!res.success) {
				headerError = res.error;
				return;
			}
			addToast('Added response header', 'Success');
			headerForm.reset();
			openHeaderModal(headerFormValues.id);
		} catch (e) {
			addToast('Failed to add response header', 'Error');
			console.error('failed to add asset header', e);
		} finally {
			isSubmitting = false;
		}
	};

	/**
	 * Delete a response header
	 * @param {string} id asset id
	 * @param {string} headerID
	 */
	const onClickDeleteHeader = async (id, headerID) => {
		const action = api.asset.deleteHeader(id, headerID);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
				openHeaderModal(id);
			})
			.catch((e) => {
				addToast('Failed to delete response header', 'Error');
				console.error('failed to delete asset header', e);
			});
		return action;
	};

	/**
	 * Show only the lists of the picked type as options
	 */
	const setAllowDenyOptions = () => {
		let entries = [];
		switch (allowDenyType) {
			case 'allow':
				entries = allAllowDeny.filter((entry) => entry.allowed);
				break;
			case 'deny':
				entries = allAllowDeny.filter((entry) => !entry.allowed);
				break;
		}
		allowDenyMap = BiMap.FromArrayOfObjects(entries);
	};

	const onChangeAllowDenyType = () => {
		selectedAllowDeny = [];
		filterError = '';
		setAllowDenyOptions();
	};

	/**
	 * Open the filters modal for an asset
	 * @param {string} id
	 */
	const openFilterModal = async (id) => {
		try {
			showIsLoading();
			const res = await api.asset.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			// the asset may use the lists of its company and the global lists
			const companyID = res.data.allowDenyCompanyID ?? null;
			allAllowDeny = await fetchAllRows((options) =>
				api.allowDeny.getAllOverview(options, companyID)
			);
			const current = res.data.allowDeny ?? [];
			if (current.length) {
				allowDenyType = current[0].allowed ? 'allow' : 'deny';
			} else {
				allowDenyType = 'none';
			}
			setAllowDenyOptions();
			selectedAllowDeny = current
				.map((entry) => allowDenyMap.byKey(entry.id))
				.filter((name) => !!name);
			filterAssetID = id;
			filterAssetPath = res.data.path;
			filterError = '';
			isFilterModalVisible = true;
		} catch (e) {
			addToast('Failed to open filters', 'Error');
			console.error('failed to open asset filter modal', e);
		} finally {
			hideIsLoading();
		}
	};

	const closeFilterModal = () => {
		filterError = '';
		filterAssetID = null;
		isFilterModalVisible = false;
	};

	const onSubmitFilters = async () => {
		filterError = '';
		const ids =
			allowDenyType === 'none' ? [] : selectedAllowDeny.map((name) => allowDenyMap.byValue(name));
		if (allowDenyType !== 'none' && !ids.length) {
			filterError = 'Select one or more lists, or pick None';
			return;
		}
		try {
			isSubmitting = true;
			const res = await api.asset.setAllowDeny(filterAssetID, ids);
			if (!res.success) {
				filterError = res.error;
				return;
			}
			addToast('Saved filters', 'Success');
			closeFilterModal();
			refreshAssets();
		} catch (e) {
			addToast('Failed to save filters', 'Error');
			console.error('failed to save asset filters', e);
		} finally {
			isSubmitting = false;
		}
	};

	/**
	 * Delete an asset
	 * @param {string} id
	 */
	const onClickDelete = async (id) => {
		const action = api.asset.delete(id);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
				addToast('Deleted asset', 'Success');
				refreshAssets();
			})
			.catch((e) => {
				addToast('Failed to delete asset', 'Error');
				console.error('failed to delete asset', e);
			});
		return action;
	};

	const openDeleteAlert = async (asset) => {
		isDeleteAlertVisible = true;
		deleteValues.id = asset.id;
		deleteValues.name = asset.name;
		deleteValues.path = asset.path;
	};

	const onClickPreview = async (path) => {
		if ($page.params.domain === 'shared' || isCompanyFolder) {
			const viewPath = isCompanyFolder ? `${companyAssetsKey}/${path}` : path;
			const res = await api.asset.getRaw('shared', viewPath);
			if (!res.success) {
				addToast('Failed to get asset', 'Error');
				console.error('failed to get asset', res.error);
				return;
			}
			const binaryData = atob(res.data.file);
			const byteArray = new Uint8Array(binaryData.length);
			for (let i = 0; i < binaryData.length; i++) {
				byteArray[i] = binaryData.charCodeAt(i);
			}
			// isolate html and other active content in a sandbox so a preview
			// can not run script on the admin origin
			openPreviewBytes(byteArray, res.data.mimeType);
		} else {
			// a real domain asset opens on the phishing origin, separate from admin
			window.open(`https://${$page.params.domain}/${path}`, '_blank', 'noopener,noreferrer');
		}
	};

	/**
	 * Check if a file path represents an image
	 * @param {string} path
	 */
	const isImageFile = (path) => {
		const imageExtensions = ['.jpg', '.jpeg', '.png', '.gif', '.bmp', '.webp', '.svg', '.ico'];
		const extension = path.toLowerCase().substring(path.lastIndexOf('.'));
		return imageExtensions.includes(extension);
	};

	// image types allowed in a thumbnail data: url, keyed by file extension
	const THUMBNAIL_MIME_BY_EXTENSION = {
		'.jpg': 'image/jpeg',
		'.jpeg': 'image/jpeg',
		'.png': 'image/png',
		'.gif': 'image/gif',
		'.bmp': 'image/bmp',
		'.webp': 'image/webp',
		'.svg': 'image/svg+xml',
		'.ico': 'image/x-icon'
	};
	const THUMBNAIL_MIME_TYPES = new Set(Object.values(THUMBNAIL_MIME_BY_EXTENSION));

	/**
	 * Pick a safe image type for a thumbnail. The reported type is used only when
	 * it is a known image type, otherwise the extension decides.
	 * @param {string} path
	 * @param {string} reported
	 * @returns {string|null}
	 */
	const thumbnailMimeType = (path, reported) => {
		const base = (reported || '').split(';')[0].trim().toLowerCase();
		if (THUMBNAIL_MIME_TYPES.has(base)) {
			return base;
		}
		const extension = path.toLowerCase().substring(path.lastIndexOf('.'));
		return THUMBNAIL_MIME_BY_EXTENSION[extension] || null;
	};

	/**
	 * Get image URL for preview
	 * @param {string} path
	 */
	const getImagePreviewUrl = async (path) => {
		try {
			// Domain assets are loaded through the admin API as well, because the
			// admin CSP only allows images from self, data: and blob:.
			let res;
			if ($page.params.domain === 'shared' || isCompanyFolder) {
				const viewPath = isCompanyFolder ? `${companyAssetsKey}/${path}` : path;
				res = await api.asset.getRaw('shared', viewPath);
			} else {
				res = await api.asset.getRaw($page.params.domain, path);
			}
			if (!res.success) {
				return null;
			}

			// The thumbnail is a data: url, never a blob: url. A blob url lives on
			// the admin origin, so opening it in a tab would run any script in an
			// svg (or a file whose type is html) as the admin. Browsers refuse a
			// top level navigation to a data: url, and an <img> never runs svg
			// script. The type is picked from a fixed list of image types so
			// the server reported type can not turn the thumbnail into a page.
			const type = thumbnailMimeType(path, res.data.mimeType);
			if (!type || typeof res.data.file !== 'string') {
				return null;
			}
			return `data:${type};base64,${res.data.file}`;
		} catch (e) {
			console.error('failed to get image preview', e);
			return null;
		}
	};

	/**
	 * Handle mouse enter for image preview popover
	 * @param {MouseEvent} event
	 * @param {string} path
	 * @param {string} name
	 */
	const handleImageMouseEnter = async (event, path, name) => {
		// Clear any pending hide timeout
		if (hideTimeout) {
			clearTimeout(hideTimeout);
			hideTimeout = null;
		}

		const rect = /** @type {HTMLElement} */ (event.target).getBoundingClientRect();
		popoverPosition = {
			x: rect.right + 10,
			y: rect.top
		};
		hoveredImageName = name;
		hoveredImageUrl = await getImagePreviewUrl(path);
	};

	/**
	 * Handle mouse leave for image preview popover
	 */
	const handleImageMouseLeave = () => {
		hideTimeout = setTimeout(() => {
			hoveredImageUrl = null;
			hoveredImageName = '';
			hideTimeout = null;
		}, 100);
	};

	/**
	 * Handle mouse enter on popover to keep it visible
	 */
	const handlePopoverMouseEnter = () => {
		if (hideTimeout) {
			clearTimeout(hideTimeout);
			hideTimeout = null;
		}
	};

	/**
	 * Handle mouse leave on popover to hide it
	 */
	const handlePopoverMouseLeave = () => {
		hoveredImageUrl = null;
		hoveredImageName = '';
	};
</script>

<HeadTitle title="Assets ({isCompanyFolder ? 'company' : $page.params.domain})" />
<main>
	<a
		href="/asset/"
		class="pc-focus mb-2 inline-flex items-center gap-1 rounded-sm text-sm text-cta-blue dark:text-highlight-blue hover:underline"
	>
		<svg class="h-4 w-4" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
			<path
				fill-rule="evenodd"
				d="M12.79 5.23a.75.75 0 0 1-.02 1.06L8.83 10l3.94 3.71a.75.75 0 1 1-1.04 1.08l-4.5-4.25a.75.75 0 0 1 0-1.08l4.5-4.25a.75.75 0 0 1 1.06.02Z"
				clip-rule="evenodd"
			/>
		</svg>
		Back to assets
	</a>
	<Headline docSlug="assets" preserveCase>
		{#if isCompanyFolder}
			<span class="uppercase">Company assets</span>
		{:else}
			<span class="uppercase whitespace-nowrap">Assets:</span>
			<!-- the host moves to its own line as a whole and only breaks when it is wider than the line -->
			<span class="inline-block max-w-full select-all [overflow-wrap:anywhere]">{domainParts.join('.')}</span>
		{/if}
	</Headline>
	<BigButton onclick={openCreateModal}>New asset</BigButton>
	<BulkActionBar
		count={$selection.size}
		noun="asset"
		ondelete={() => (isBulkDeleteAlertVisible = true)}
		onclear={() => selection.clear()}
	/>
	<Table
		selectable
		{headerState}
		ontoggleAll={(detail) => selection.setPageSelection(selectablePageIds, detail)}
		columns={[
			{ column: 'Name', size: 'large' },
			{ column: 'Preview', size: 'small' },
			{ column: 'Description', size: 'large' },
			{ column: 'Path', size: 'large' }
		]}
		sortable={['Name', 'Description', 'Path']}
		hasData={!!assets.length}
		hasNextPage={assetsHasNextPage}
		plural="assets"
		pagination={tableURLParams}
		isGhost={isTableLoading}
	>
		{#each assets as asset}
			<TableRow>
				{#if showMultiSelect}
					<TableCellCheckbox
						checked={$selection.has(asset.id)}
						disabled={isRowDisabled(asset)}
						onchange={() => selection.toggle(asset.id)}
					/>
				{/if}
				<TableCell wrap>
					<div class="!flex items-center">
						<button
							class="pc-cell-link truncate py-1 text-left"
							onclick={() => {
								onClickPreview(asset.path);
							}}
						>
							{asset.name}
						</button>
						{#if asset.hasAllowDeny}
							<!-- a tag with the filters menu icon -->
							<Tag class="ml-2" title="Visitors must pass the allow or deny lists">
								<svg
									class="h-3 w-3"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									stroke-width="2"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-hidden="true"
								>
									<path
										d="M12 3c2.755 0 5.455.232 8.083.678.533.09.917.556.917 1.096v1.044a2.25 2.25 0 0 1-.659 1.591l-5.432 5.432a2.25 2.25 0 0 0-.659 1.591v2.927a2.25 2.25 0 0 1-1.244 2.013L9.75 21v-6.568a2.25 2.25 0 0 0-.659-1.591L3.659 7.409A2.25 2.25 0 0 1 3 5.818V4.774c0-.54.384-1.006.917-1.096A48.32 48.32 0 0 1 12 3Z"
									/>
								</svg>
								Filtered
							</Tag>
						{/if}
					</div>
				</TableCell>
				<TableCell>
					{#if isImageFile(asset.path)}
						{#await getImagePreviewUrl(asset.path)}
							<div class="w-8 h-8 animate-pulse rounded bg-gray-200 dark:bg-gray-700"></div>
						{:then imageUrl}
							{#if imageUrl}
								<button
									type="button"
									class="w-8 h-8 rounded cursor-pointer hover:opacity-80 pc-focus"
									onclick={() => onClickPreview(asset.path)}
									onmouseenter={(e) => handleImageMouseEnter(e, asset.path, asset.name)}
									onmouseleave={handleImageMouseLeave}
								>
									<img
										src={imageUrl}
										alt={asset.name}
										class="w-8 h-8 object-cover rounded"
										onerror={() => console.error('Failed to load image preview')}
									/>
								</button>
							{:else}
								<span class="text-xs text-gray-600 dark:text-gray-400">No preview</span>
							{/if}
						{:catch}
							<span class="text-xs text-red-600 dark:text-red-400">Error</span>
						{/await}
					{:else}
						<div
							class="w-8 h-8 rounded !flex items-center justify-center text-gray-400 dark:text-gray-500"
							title="No image preview"
						>
							<svg
								class="h-6 w-6"
								viewBox="0 0 24 24"
								fill="none"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
								stroke-linejoin="round"
								aria-hidden="true"
							>
								<path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z" />
								<path d="M14 3v5h5" />
							</svg>
						</div>
					{/if}
				</TableCell>
				<TableCell value={asset.description} />
				<TableCell>
					{asset.path}
				</TableCell>
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableViewButton onclick={() => onClickPreview(asset.path)} />
						{#if isCompanyFolder}
							<TableDropDownButton
								name="Copy path"
								title="Copy template reference"
								onclick={() => onClickCopyPath(asset.path)}
							/>
						{/if}
						<TableUpdateButton
							onclick={() => onClickEdit(asset)}
							{...globalButtonDisabledAttributes(asset, contextCompanyID)}
						/>
						<TableDropDownButton
							name="Response headers"
							title="Headers sent when the file is served"
							onclick={() => openHeaderModal(asset.id)}
							{...globalButtonDisabledAttributes(asset, contextCompanyID)}
						/>
						<TableDropDownButton
							name="Filters"
							title="Allow or deny lists that decide who can get the file"
							onclick={() => openFilterModal(asset.id)}
							{...globalButtonDisabledAttributes(asset, contextCompanyID)}
						/>
						<TableDropDownButton
							name="Replace file"
							title="Replace the file content with an upload"
							onclick={() => openReplaceModal(asset)}
							{...globalButtonDisabledAttributes(asset, contextCompanyID)}
						/>
						<TableDeleteButton
							onclick={() => openDeleteAlert(asset)}
							{...globalButtonDisabledAttributes(asset, contextCompanyID)}
						></TableDeleteButton>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>
	<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
		<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting} {modalMode}>
			{#if modalMode === 'update' && editContentEditable && editIsHtml}
				<!-- HTML asset: the same editor as a landing page, with live domain preview -->
				<Editor
					contentType="domain"
					{domainMap}
					baseURL={domainContext || 'example.test'}
					bind:value={editContent.value}
				>
					<div class="grid w-full grid-cols-1 gap-x-6 md:grid-cols-2 xl:grid-cols-4">
						<TextField
							width="full"
							minLength={1}
							maxLength={127}
							bind:value={formValues.name}
							optional={true}
							placeholder={'Download page'}>Name</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.description}
							optional={true}
							minLength={1}
							maxLength={255}
							placeholder="Page linked from the email">Description</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.path}
							minLength={2}
							maxLength={512}
							pattern="[a-zA-Z0-9\._\/\-]+"
							placeholder={'download/index.html'}
							toolTipText="Full path including filename. Change it to rename or move the file on save."
							>Path</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.contentType}
							optional={true}
							maxLength={255}
							placeholder={detectedContentType || 'application/octet-stream'}
							toolTipText="Content-Type sent when the file is served. Leave empty to use the type from the file extension."
							>Content type</TextField
						>
					</div>
				</Editor>
			{:else if modalMode === 'update' && editContentEditable}
				<!-- non-HTML text asset: plain code editor, no preview -->
				<div class="flex w-full flex-col gap-4">
					<div class="grid w-full grid-cols-1 gap-x-6 md:grid-cols-2 xl:grid-cols-4">
						<TextField
							width="full"
							minLength={1}
							maxLength={127}
							bind:value={formValues.name}
							optional={true}
							placeholder={'Shared styles'}>Name</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.description}
							optional={true}
							minLength={1}
							maxLength={255}
							placeholder="Styles for the landing pages">Description</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.path}
							minLength={2}
							maxLength={512}
							pattern="[a-zA-Z0-9\._\/\-]+"
							placeholder={'css/app.css'}
							toolTipText="Full path including filename. Change it to rename or move the file on save."
							>Path</TextField
						>
						<TextField
							width="full"
							bind:value={formValues.contentType}
							optional={true}
							maxLength={255}
							placeholder={detectedContentType || 'application/octet-stream'}
							toolTipText="Content-Type sent when the file is served. Leave empty to use the type from the file extension."
							>Content type</TextField
						>
					</div>
					<SimpleCodeEditor
						bind:value={editContent.value}
						language={editContent.language}
						height="large"
					/>
				</div>
			{:else}
				<FormColumns>
					<FormColumn>
						<TextField
							width="large"
							minLength={1}
							maxLength={127}
							bind:value={formValues.name}
							optional={true}
							placeholder={'Company logo'}>Name</TextField
						>
						<TextField
							width="large"
							bind:value={formValues.description}
							optional={true}
							minLength={1}
							maxLength={255}
							placeholder="Logo shown on the login page">Description</TextField
						>
						{#if modalMode === 'create'}
							<TextField
								width="large"
								bind:value={formValues.path}
								minLength={2}
								maxLength={512}
								pattern="[a-zA-Z0-9\._\/\-]+"
								optional={true}
								placeholder={'images'}
								toolTipText={pathTooltip}>Path</TextField
							>

							<FileField id="asset-files" name="files" multiple={true} fullWidth>Files</FileField>
						{:else}
							<TextField
								width="large"
								bind:value={formValues.path}
								minLength={2}
								maxLength={512}
								pattern="[a-zA-Z0-9\._\/\-]+"
								placeholder={'images/logo.png'}
								toolTipText="Full path including filename. Change it to rename or move the file on save."
								>Path</TextField
							>
							<TextField
								width="large"
								bind:value={formValues.contentType}
								optional={true}
								maxLength={255}
								placeholder={detectedContentType || 'application/octet-stream'}
								toolTipText="Content-Type sent when the file is served. Leave empty to use the type from the file extension."
								>Content type</TextField
							>
						{/if}
					</FormColumn>
				</FormColumns>
			{/if}
			<FormError message={modalError} />
			<FormFooter {closeModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<Modal
		headerText="Replace"
		description={replaceValues.path}
		visible={isReplaceVisible}
		onClose={() => (isReplaceVisible = false)}
		isSubmitting={isReplacing}
	>
		<FormGrid onsubmit={submitReplace} bind:bindTo={replaceForm} isSubmitting={isReplacing}>
			<FormColumns>
				<FormColumn>
					<FileField id="asset-replace-file" name="replaceFile" multiple={false}>File</FileField>
				</FormColumn>
			</FormColumns>
			<FormError message={replaceError} />
			<FormFooter closeModal={() => (isReplaceVisible = false)} isSubmitting={isReplacing} />
		</FormGrid>
	</Modal>
	<Modal
		headerText="Response headers"
		description={headerFormValues.path}
		visible={isHeaderModalVisible}
		onClose={closeHeaderModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onClickCreateHeader} bind:bindTo={headerForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<TextField
						bind:value={headerFormValues.key}
						maxLength={127}
						placeholder="Cache-Control"
						toolTipText="Response header name without trailing :">Key</TextField
					>
					<TextField bind:value={headerFormValues.value} maxLength={2048} placeholder="no-store"
						>Value</TextField
					>
				</FormColumn>
				<FormColumn>
					<Table
						columns={[
							{ column: 'Key', size: 'medium' },
							{ column: 'Value', size: 'medium' }
						]}
						hasData={!!headers.length}
						plural="headers"
					>
						{#each headers as header}
							<TableRow>
								<TableCell value={header.key} />
								<TableCell value={header.value} />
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
			<FormFooter closeText={'Close'} closeModal={closeHeaderModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<Modal
		headerText="Filters"
		description={filterAssetPath}
		visible={isFilterModalVisible}
		onClose={closeFilterModal}
		{isSubmitting}
	>
		<FormGrid onsubmit={onSubmitFilters} bind:bindTo={filterForm} {isSubmitting}>
			<FormColumns>
				<FormColumn>
					<SelectSquare
						label="Filtering"
						toolTipText="Use allow lists or deny lists, not both"
						options={filteringOptions}
						width="small"
						bind:value={allowDenyType}
						onChange={onChangeAllowDenyType}
					/>
					{#if allowDenyType !== 'none'}
						<div class="mt-4">
							<TextFieldMultiSelect
								id="allowDenyIDs"
								toolTipText="Lists of this type that the asset can use"
								bind:value={selectedAllowDeny}
								options={Array.from(allowDenyMap.values())}>Lists</TextFieldMultiSelect
							>
						</div>
					{/if}
					<p
						class="text-sm text-gray-600 dark:text-gray-400 mt-4 max-w-md transition-colors duration-200"
					>
						Visitors that do not pass the lists get the not found response. Browsers and proxies do
						not cache a filtered file unless the asset has a Cache-Control header.
					</p>
				</FormColumn>
			</FormColumns>
			<FormError message={filterError} />
			<FormFooter closeModal={closeFilterModal} {isSubmitting} />
		</FormGrid>
	</Modal>
	<DeleteAlert
		name={deleteValues.name || deleteValues.path || 'Unnamed asset'}
		onClick={() => onClickDelete(deleteValues.id)}
		bind:isVisible={isDeleteAlertVisible}
	></DeleteAlert>
	<DeleteAlert
		title="Delete assets"
		name={`${$selection.size} asset${$selection.size === 1 ? '' : 's'}`}
		onClick={onClickBulkDelete}
		confirm
		bind:isVisible={isBulkDeleteAlertVisible}
	></DeleteAlert>

	<!-- Image Preview Popover -->
	{#if hoveredImageUrl}
		<div
			class="fixed z-50 bg-white dark:bg-gray-800 border border-gray-300 dark:border-gray-600 rounded-lg shadow-lg p-2 max-w-xs"
			style="left: {popoverPosition.x}px; top: {popoverPosition.y}px;"
			onmouseenter={handlePopoverMouseEnter}
			onmouseleave={handlePopoverMouseLeave}
			role="tooltip"
			aria-label="Image preview"
		>
			<img
				src={hoveredImageUrl}
				alt={hoveredImageName}
				class="max-w-full max-h-64 object-contain rounded"
				onerror={() => console.error('Failed to load popover image')}
			/>
			<div class="text-xs text-gray-600 dark:text-gray-300 mt-1 truncate">{hoveredImageName}</div>
		</div>
	{/if}
</main>
