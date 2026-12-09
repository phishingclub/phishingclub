<script>
	import { api } from '$lib/api/apiProxy.js';
	import Note from '$lib/components/Note.svelte';
	import { onMount, tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/stores';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import {
		eventDisplayNames,
		webhookEventOptions,
		webhookEventsFromBinary,
		webhookEventsToBinary
	} from '$lib/consts/events.js';
	import Headline from '$lib/components/Headline.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import { addToast } from '$lib/store/toast';
	import { AppStateService } from '$lib/service/appState';
	import {
		browserTimeZone,
		dailySlotWindow,
		dailySlotsPayload,
		dailySlotsFromCampaign,
		timeZoneLabel
	} from '$lib/utils/dailySlots';
	import { getModalText } from '$lib/utils/common';
	import { globalButtonDisabledAttributes } from '$lib/utils/form';
	import { fetchAllRows, isTimeLarger, local_yyyy_mm_dd } from '$lib/utils/api-utils';
	import { BiMap } from '$lib/utils/maps';
	import TextFieldSelect from '$lib/components/TextFieldSelect.svelte';
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import DateTimeField from '$lib/components/DateTimeField.svelte';
	import DefaultDateHint from '$lib/components/form/DefaultDateHint.svelte';
	import TextFieldMultiSelect from '$lib/components/TextFieldMultiSelect.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import AllowListingModal from '$lib/components/AllowListingModal.svelte';
	import TableViewButton from '$lib/components/table/TableViewButton.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import DateField from '$lib/components/DateField.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import FieldLabel from '$lib/components/form/FieldLabel.svelte';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import TableCopyButton from '$lib/components/table/TableCopyButton.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import { toEvent } from '$lib/utils/events';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import TableDropDownButton from '$lib/components/table/TableDropDownButton.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TestLabel from '$lib/components/TestLabel.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import { campaignStatus } from '$lib/utils/campaignStatus.js';
	import TableCellCheckbox from '$lib/components/table/TableCellCheckbox.svelte';
	import BulkActionBar from '$lib/components/table/BulkActionBar.svelte';
	import {
		createTableSelection,
		headerSelectionState,
		runBulkDelete
	} from '$lib/service/tableSelection.js';
	import BigButton from '$lib/components/BigButton.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import ToIcon from '$lib/components/ToIcon.svelte';
	import Datetime from '$lib/components/Datetime.svelte';
	import JitterSlider from '$lib/components/JitterSlider.svelte';
	import RelativeTime from '$lib/components/RelativeTime.svelte';
	import { shortRelative } from '$lib/utils/shortRelative.js';
	import AutoRefresh from '$lib/components/AutoRefresh.svelte';
	import CheckboxField from '$lib/components/CheckboxField.svelte';
	import ConditionalDisplay from '$lib/components/ConditionalDisplay.svelte';
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import ToolTip from '$lib/components/ToolTip.svelte';
	import LanguageRouteFields from '$lib/components/LanguageRouteFields.svelte';
	import { languageName } from '$lib/utils/languages.js';
	import {
		commonLanguages,
		hasLanguageRows,
		LANGUAGE_FIELD,
		languageRoutingErrors,
		oneLanguageOnlyText,
		routedCodes as routedCodesOf,
		sentLanguages,
		sentLanguagesText,
		sharedMainLanguage,
		valueMap
	} from '$lib/utils/languageRouting.js';

	let currentStep = $state(1);

	const campaignSteps = [
		{ name: 'Info' },
		{ name: 'Recipients' },
		{ name: 'Schedule' },
		{ name: 'Miscellaneous' },
		{ name: 'Review' }
	];

	const wizardSecondaryButtonClass =
		'pc-focus min-w-[6rem] inline-flex items-center justify-center gap-1 px-4 py-2 rounded-md border border-gray-300 bg-transparent hover:bg-gray-100 text-slate-700 dark:bg-gray-700 dark:hover:bg-gray-600 dark:border-gray-500 dark:text-gray-100 text-sm font-bold uppercase transition-colors duration-200 disabled:opacity-50 disabled:cursor-not-allowed';
	const quickTimeButtonClass =
		'pc-focus inline-flex items-center h-8 px-2.5 rounded-md border border-slate-300 dark:border-gray-700/60 text-xs font-medium text-slate-600 dark:text-gray-300 bg-white dark:bg-gray-900/60 hover:bg-gray-100 dark:hover:bg-gray-700/60 transition-colors duration-200';

	const testOptions = [
		{
			label: 'Production',
			value: false,
			icon: ''
		},
		{
			label: 'Test',
			value: true,
			icon: ''
		}
	];

	const saveSubbmitedDataOptions = [
		{
			label: 'Yes',
			value: true,
			icon: ''
		},
		{
			label: 'No',
			value: false,
			icon: ''
		}
	];

	// force data collection off when anonymous, without overwriting the user's saved
	// choices in case they toggle anonymous back off

	const filteringOptions = [
		{
			label: 'None',
			value: 'none',
			icon: ''
		},
		{
			label: 'Allow',
			value: 'allow',
			icon: ''
		},

		{
			label: 'Deny',
			value: 'deny',
			icon: ''
		}
	];

	const scheduleOptions = [
		{
			label: 'Time Box',
			value: 'basic',
			icon: '🕒',
			description: 'Send within defined time box'
		},
		{
			label: 'Daily Slots',
			value: 'schedule',
			icon: '📅',
			description: 'Schedule specific times each day'
		},
		{
			label: 'Self Managed',
			value: 'self-managed',
			icon: '🔧',
			description: 'Handle delivery manually'
		}
	];

	// webhook data level descriptions:
	// - none: only send event type and timestamp - no campaign info, emails, or data
	// - basic: send campaign name and event, but exclude emails and submission data
	// - full: include all information: emails, captured credentials, and submission data
	const webhookDataLevelOptions = [
		{
			label: 'Minimum',
			value: 'none'
		},
		{
			label: 'Basic',
			value: 'basic'
		},
		{
			label: 'Full',
			value: 'full'
		}
	];

	// human-readable display names for webhook events (shared with the script editor)
	const webhookEventDisplayNames = eventDisplayNames;

	// create display options array with nice names
	const webhookEventDisplayOptions = webhookEventOptions.map((event) => ({
		value: event,
		label: webhookEventDisplayNames[event] || event
	}));

	// helper to get display name for an event
	const getEventDisplayName = (eventValue) => {
		return webhookEventDisplayNames[eventValue] || eventValue;
	};

	let deleteValues = $state({
		id: null,
		name: null
	});

	let speedIndex = $state(0); // This will correspond to SPREAD_MANUAL initially

	const appStateService = AppStateService.instance;
	let contextCompanyID = $state(null);
	let campaigns = $state.raw([]);
	let includeTestCampaigns = $state(true);

	// handler for when include test campaigns toggle changes
	const handleIncludeTestToggleChange = async () => {
		await tick();
		await refreshCampaigns();
	};
	let campaignsHasNextPage = $state(false);

	// multi select
	const selection = createTableSelection();
	let isBulkDeleteAlertVisible = $state(false);
	const isRowDisabled = (c) => globalButtonDisabledAttributes(c, contextCompanyID).disabled;
	let selectablePageIds = $derived(
		(campaigns ?? [])
			.filter((c) => !globalButtonDisabledAttributes(c, contextCompanyID).disabled)
			.map((c) => c.id)
	);
	let headerState = $derived(headerSelectionState($selection, selectablePageIds));
	let showMultiSelect = $derived((campaigns ?? []).length > 0);
	const onClickBulkDelete = async () => {
		await runBulkDelete({ ids: [...$selection], deleteFn: api.campaign.delete, noun: 'campaign' });
		await refreshCampaigns();
		return { success: true };
	};
	let templateMap = $state.raw(new BiMap({}));
	// template rows by id, used to compare the lure settings of a pool
	let templateRowsByID = $state.raw({});
	// names of pool templates that are no longer usable when editing or copying
	let missingPoolTemplates = $state([]);
	// the template language and the language rows of each listed template by
	// id, taken from the template list rows
	let poolTemplateLanguages = $derived(
		Object.fromEntries(
			Object.values(templateRowsByID)
				.map((row) => [row.id, languageInfoOf(row)])
				.filter(([, info]) => info)
		)
	);
	// Language by errors by field: routeBy, default, routes
	let languageErrors = $state({});
	// recipients per language code from the Recipients step, null when not known
	let languageCounts = $state(null);
	let recipientGroupsByID = $state.raw({});
	let recipientGroupMap = $state.raw(new BiMap({}));
	let recipientGroupRecipients = $state.raw({}); // stores actual recipients for each group
	let isRecipientModalVisible = $state(false);
	let denyPages = [];
	let denyPageMap = $state.raw(new BiMap({}));
	let allowDenyMap = $state.raw(new BiMap({}));
	let webhookMap = $state.raw(new BiMap({}));
	// scripts reuse the webhook event bit map and data levels. The feature is
	// only shown when the server has it enabled (the list endpoint returns 404
	// otherwise).
	let scriptMap = $state.raw(new BiMap({}));
	let scriptsEnabled = $state(false);
	let modalMode = $state(null);
	let scheduleType = $state('basic');
	let allowDenyType = $state('none');
	let allAllowDeny = [];
	let showSecurityOptions = $state(false);
	let lateScheduleEnabled = $state(false);
	let showAdvancedOptionsStep3 = $state(false);
	let showAdvancedOptionsStep4 = $state(false);

	// campaign defaults of the company in context, company values first then
	// global. Only loaded for a new or copied campaign, null otherwise.
	let campaignDefaults = $state.raw(null);
	// a date follows its default until the user sets or clears it
	let followsDefault = $state({ closeAt: false, anonymizeAt: false, dataAnonymizeAt: false });
	const dateDefaultKey = {
		closeAt: 'closeAfterDays',
		anonymizeAt: 'anonymizeAfterDays',
		dataAnonymizeAt: 'dataAnonymizeAfterDays'
	};

	const fetchCampaignDefaults = async () => {
		try {
			const res = await api.company.campaignDefaults.getResolved(contextCompanyID);
			if (res.success) {
				return res.data;
			}
			addToast('Failed to load campaign defaults', 'Error');
		} catch (e) {
			addToast('Failed to load campaign defaults', 'Error');
			console.error('failed to load campaign defaults', e);
		}
		return null;
	};

	const dateDefaultDays = (field) => campaignDefaults?.[dateDefaultKey[field]] ?? null;

	// every date with a default starts following it
	const followDateDefaults = () => {
		followsDefault = {
			closeAt: dateDefaultDays('closeAt') !== null,
			anonymizeAt: dateDefaultDays('anonymizeAt') !== null,
			dataAnonymizeAt: dateDefaultDays('dataAnonymizeAt') !== null
		};
		// the close date is in the advanced options, show them when it is filled
		if (followsDefault.closeAt) {
			showAdvancedOptionsStep3 = true;
		}
	};

	// the value each following date was last given, so a change event that
	// keeps the same date does not stop it from following
	let defaultDateValues = { closeAt: null, anonymizeAt: null, dataAnonymizeAt: null };

	// the user picked another date, it no longer follows its default
	const stopFollowingDefault = (field, value) => {
		if (!followsDefault[field]) return;
		if (value && sameMinute(value, defaultDateValues[field])) return;
		followsDefault = { ...followsDefault, [field]: false };
	};

	const clearDefaultDate = (field) => {
		formValues[field] = null;
		followsDefault = { ...followsDefault, [field]: false };
	};

	const useDefaultDate = (field) => {
		followsDefault = { ...followsDefault, [field]: true };
	};

	// adds whole days on the local calendar so the clock time stays the same
	// across daylight saving changes
	const addLocalDays = (value, days) => {
		const d = new Date(value);
		d.setDate(d.getDate() + days);
		return d;
	};

	const sameMinute = (a, b) => {
		if (!a || !b) return !a && !b;
		return Math.floor(new Date(a).getTime() / 60000) === Math.floor(new Date(b).getTime() / 60000);
	};

	// keeps the dates that follow a default in step with the schedule. Close is
	// days after the last send, the anonymize dates are days after close and
	// stay empty without a close date. An anonymous campaign is anonymized at
	// close, so it takes no anonymize defaults.
	const syncDefaultDates = (defaults, follows, sendStartAt, sendEndAt, closeAt, isAnonymous) => {
		if (!defaults) return;
		let close = closeAt;
		if (follows.closeAt && defaults.closeAfterDays != null) {
			const lastSend = sendEndAt ?? sendStartAt;
			const want = lastSend ? addLocalDays(lastSend, defaults.closeAfterDays) : null;
			defaultDateValues.closeAt = want;
			if (!sameMinute(want, closeAt)) {
				formValues.closeAt = want ? want.toISOString() : null;
			}
			close = want;
		}
		const fromClose = (days) => (close && days != null ? addLocalDays(close, days) : null);
		if (follows.anonymizeAt) {
			const want = isAnonymous ? null : fromClose(defaults.anonymizeAfterDays);
			defaultDateValues.anonymizeAt = want;
			if (!sameMinute(want, formValues.anonymizeAt)) {
				formValues.anonymizeAt = want ? want.toISOString() : null;
			}
		}
		if (follows.dataAnonymizeAt) {
			const want = isAnonymous ? null : fromClose(defaults.dataAnonymizeAfterDays);
			defaultDateValues.dataAnonymizeAt = want;
			if (!sameMinute(want, formValues.dataAnonymizeAt)) {
				formValues.dataAnonymizeAt = want ? want.toISOString() : null;
			}
		}
	};

	const daysText = (n) => (n === 1 ? '1 day' : `${n} days`);

	// the line under a date that has a default: what it follows, or that the
	// user set it themselves
	const defaultDateHint = (field, follows, value, defaults, isAnonymous, schedule) => {
		const days = defaults?.[dateDefaultKey[field]];
		if (days == null) return '';
		if (field !== 'closeAt' && isAnonymous) return '';
		const source = defaults.sources?.[dateDefaultKey[field]] === 'company' ? 'company' : 'global';
		const after = field === 'closeAt' ? 'the last send' : 'close';
		if (!follows[field]) {
			return `Default is ${daysText(days)} after ${after}.`;
		}
		if (!value) {
			if (field === 'closeAt' && schedule === 'self-managed') {
				return `Self managed campaigns have no last send, so the ${source} default of ${daysText(days)} is not used.`;
			}
			return field === 'closeAt'
				? `Fills in ${daysText(days)} after the last send once the sending dates are set (${source} default).`
				: `Fills in ${daysText(days)} after close once a close date is set (${source} default).`;
		}
		return `${daysText(days)} after ${after} (${source} default).`;
	};
	// true when the company context provisions recipients via SCIM
	let companyHasScim = $state(false);
	// true while the current late schedule checkbox state came from the SCIM default
	// (drives the explanatory tooltip)
	let lateScheduleAutoSelected = $state(false);
	// tracks the previous "eligible for the SCIM default" state so the default is
	// applied only on the transition into eligibility (an edge), never continuously
	let prevLateScheduleEligible = false;

	// self managed with a pool, which an anonymous campaign can not have
	let selfManagedPool = $derived(
		scheduleType === 'self-managed' && formValues.templates.length > 1
	);
	// self managed with Language by picking more than one language, which an
	// anonymous campaign can not have either
	let selfManagedLanguages = $derived(
		scheduleType === 'self-managed' &&
			(routedCodes.length > 1 || formValues.languageRouteBy === LANGUAGE_FIELD)
	);
	let anonymousSelfManaged = $derived(formValues.isAnonymous && scheduleType === 'self-managed');
	// reactive: true when at least one selected recipient group is dynamic
	let hasDynamicGroup = $derived(
		formValues.recipientGroups.some((label) => {
			const id = recipientGroupMap.byValue(label);
			return recipientGroupsByID[id]?.isDynamic === true;
		})
	);

	// Daily Slots: the delivery window shown in the review step and the fields sent
	// to the backend, which builds the same windows in the same zone. sendStartAt and
	// sendEndAt follow the window, so late schedule and the other send time checks
	// work the same as for Time Box.
	let dailySlotPreview = $state.raw(null);
	let dailySlotData = $state.raw(null);

	// returns true if sendStartAt is more than 24h in the future (late scheduling is meaningful)
	const lateScheduleAvailable = (sendStartAt) => {
		if (!sendStartAt) return false;
		return new Date(sendStartAt).getTime() - Date.now() > 24 * 60 * 60 * 1000;
	};

	// tooltip for the late schedule checkbox, explains the SCIM auto-selection while
	// it is in effect, otherwise the normal availability/behavior hint
	let lateScheduleToolTip = $derived(
		!lateScheduleAvailable(formValues.sendStartAt)
			? 'Send start must be more than 24 hours in the future to use late scheduling.'
			: lateScheduleAutoSelected && lateScheduleEnabled
				? 'Auto-selected: this company uses SCIM, so recipients are resolved at send time. Uncheck to use the group as it is now.'
				: 'When enabled, recipients are resolved and the campaign is scheduled 24 hours before send start, not at creation.'
	);

	const defaultSendField = 'Email';
	const defaultSendOrder = 'Random';
	const sortField = new BiMap({
		Email: 'email',
		Name: 'name',
		Phone: 'phone',
		Position: 'position',
		Department: 'department',
		City: 'city',
		Country: 'country',
		Misc: 'misc',
		Language: 'language',
		'Extra ID': 'extraID'
	});

	// recipient field that decides how a template pool is mixed
	const defaultTemplateMixBy = 'Department';
	const templateMixBy = new BiMap({
		Department: 'department',
		Position: 'position',
		City: 'city',
		Country: 'country',
		Misc: 'misc',
		Everyone: 'none'
	});

	const sortOrder = new BiMap({
		'A to Z (ascending)': 'asc',
		'Z to A (descending)': 'desc',
		Random: 'random'
	});

	const dayMap = {
		0: 'Sunday',
		1: 'Monday',
		2: 'Tuesday',
		3: 'Wednesday',
		4: 'Thursday',
		5: 'Friday',
		6: 'Saturday'
	};

	const SPREAD_MANUAL = 'manual';
	const SPREAD_IMMEDIATE = 'immediate';
	const SPREAD_1MIN = '1min';
	const SPREAD_2MIN = '2min';
	const SPREAD_5MIN = '5min';
	const SPREAD_10MIN = '10min';
	const SPREAD_20MIN = '20min';
	const SPREAD_30MIN = '30min';
	const SPREAD_1HOUR = '1hour';
	const SPREAD_2HOUR = '2hour';
	const SPREAD_5HOUR = '5hour';
	const SPREAD_12HOUR = '12hour';
	const SPREAD_24HOUR = '24hour';

	const spreadOptionMap = new BiMap({
		Manual: SPREAD_MANUAL,
		'1 minute': SPREAD_1MIN,
		'2 minutes': SPREAD_2MIN,
		'5 minutes': SPREAD_5MIN,
		'10 minutes': SPREAD_10MIN,
		'20 minutes': SPREAD_20MIN,
		'30 minutes': SPREAD_30MIN,
		'1 hour': SPREAD_1HOUR,
		'2 hours': SPREAD_2HOUR,
		'5 hours': SPREAD_5HOUR,
		'12 hours': SPREAD_12HOUR,
		'24 hours': SPREAD_24HOUR
	});

	let spreadOption = $state(SPREAD_MANUAL);

	const getSpreadMilliseconds = (spreadOption) => {
		switch (spreadOption) {
			case SPREAD_IMMEDIATE:
				return 0;
			case SPREAD_1MIN:
				return 60000;
			case SPREAD_2MIN:
				return 120000;
			case SPREAD_5MIN:
				return 300000;
			case SPREAD_10MIN:
				return 600000;
			case SPREAD_20MIN:
				return 1200000;
			case SPREAD_30MIN:
				return 1800000;
			case SPREAD_1HOUR:
				return 3600000;
			case SPREAD_2HOUR:
				return 7200000;
			case SPREAD_5HOUR:
				return 18000000;
			case SPREAD_12HOUR:
				return 43200000;
			case SPREAD_24HOUR:
				return 86400000;
			default:
				return null;
		}
	};

	let form = $state.raw(null);
	// Language by routes and default set aside while the wizard is open
	let languageKept = $state({});
	let formValues = $state({
		name: null,
		sendStartAt: null,
		sendEndAt: null,
		scheduledStartAt: null,
		scheduledEndAt: null,
		closeAt: null,
		anonymizeAt: null,
		dataAnonymizeAt: null,
		templates: [],
		templateMixBy: defaultTemplateMixBy,
		languageRouteBy: '',
		languageDefault: '',
		languageRoutes: valueMap(),
		sortField: defaultSendField,
		sortOrder: defaultSendOrder,
		recipientGroups: [],
		allowDeny: [],
		denyPageValue: null,
		evasionPageValue: null,
		constraintWeekDays: [],
		contraintStartTime: null,
		contraintEndTime: null,
		constraintTimeZone: browserTimeZone(),
		saveSubmittedData: true,
		saveBrowserMetadata: false,
		isAnonymous: false,
		isTest: false,
		obfuscate: false,
		selectedCount: 0,
		webhooks: [], // array of {id, includeData, events}
		scripts: [], // array of {id, includeData, events}
		jitterMin: 0,
		jitterMax: 0
	});

	let modalError = $state('');
	let isModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(false);
	let modalText = $derived(getModalText('campaign', modalMode));
	let isValidatingName = $state(false);
	let weekDaysAvailable = $derived(
		formValues.scheduledStartAt && formValues.scheduledEndAt
			? weekDaysAvailableBetween(formValues.scheduledStartAt, formValues.scheduledEndAt)
			: []
	);
	let isDeleteAlertVisible = $state(false);
	let allowListingModal;
	let isClearDeviceCodesAlertVisible = $state(false);
	let clearDeviceCodesValues = $state({
		id: null,
		name: null
	});

	// full template details for the review step, fetched at most once per template
	// and cleared when the templates are loaded again
	let templateDetailsCache = {};
	// ids whose details fetch failed. they stay cached while the review step is
	// open so form changes do not fetch again, and are dropped when it is left
	let failedTemplateDetailIDs = new Set();
	const dropFailedTemplateDetails = () => {
		for (const id of failedTemplateDetailIDs) {
			delete templateDetailsCache[id];
		}
		failedTemplateDetailIDs.clear();
	};

	/**
	 * gives the template row when it already has the email or api sender, else one
	 * cached fetch, so the review step does not fetch again on every form change
	 */
	const getTemplateDetails = (templateName) => {
		if (!templateName) return null;
		const templateID = templateMap.byValue(templateName);
		if (!templateID) return null;
		const row = templateRowsByID[templateID];
		if (row && (row.email || row.apiSender)) {
			return row;
		}
		if (!templateDetailsCache[templateID]) {
			const pending = api.campaignTemplate
				.getByID(templateID, true)
				.then((res) => {
					if (!res.success) {
						throw new Error(res.error);
					}
					return res.data;
				})
				.catch((e) => {
					// failing after the review step was left, the entry is dropped
					// at once so the next visit retries
					// an entry replaced meanwhile is left alone
					if (templateDetailsCache[templateID] === pending) {
						if (currentStep !== 5) {
							delete templateDetailsCache[templateID];
						} else {
							failedTemplateDetailIDs.add(templateID);
						}
					}
					throw e;
				});
			templateDetailsCache[templateID] = pending;
		}
		return templateDetailsCache[templateID];
	};

	const tableURLParams = newTableURLParams();

	onMount(() => {
		const context = appStateService.getContext();
		if (context) {
			contextCompanyID = context.companyID;
		}

		// detect whether the company context provisions recipients via SCIM so the
		// scheduling step can default to late scheduling. A missing config (404) just
		// means SCIM is off; the response handler does not toast on this.
		if (contextCompanyID) {
			(async () => {
				try {
					const res = await api.company.scim.getByCompanyID(contextCompanyID);
					companyHasScim = !!(res && res.success && res.data && res.data.enabled);
				} catch (e) {
					companyHasScim = false;
				}
			})();
		}

		(async () => {
			showIsLoading();
			isTableLoading = true;
			try {
				await refreshCampaigns();
				tableURLParams.onChange(refreshCampaigns);

				// Check if we should auto-open the update modal
				const updateId = $page.url.searchParams.get('update');
				if (updateId) {
					// Clear the URL parameter
					const url = new URL($page.url);
					url.searchParams.delete('update');
					goto(url.pathname + url.search, { replaceState: true });

					// Open the update modal
					try {
						await openUpdateModal(updateId);
					} catch (e) {
						addToast('Failed to open campaign for editing', 'Error');
						console.error('Failed to open update modal:', e);
					}
				}
			} catch (e) {
				addToast('Failed to load data', 'Error');
				console.error('failed to load data', e);
			} finally {
				hideIsLoading();
				isTableLoading = false;
			}
		})();
		return () => {
			tableURLParams.unsubscribe();
		};
	});

	// relative dates tick every minute, the full date is in the title
	let relativeNow = $state(Date.now());
	onMount(() => {
		const id = setInterval(() => (relativeNow = Date.now()), 60000);
		return () => clearInterval(id);
	});

	// same tones as the campaign detail header
	const statusTone = (c) => campaignStatus(c).tone;

	// "HH:MM" in the same locale clock format as the Start and End values
	const formatClock = (hhmm) => {
		const [h, m] = String(hhmm).split(':').map(Number);
		if (Number.isNaN(h) || Number.isNaN(m)) return hhmm;
		return new Date(2000, 0, 1, h, m).toLocaleTimeString(undefined, { timeStyle: 'short' });
	};

	// splits "Name <address>" so name and address get a line each
	const splitFromHeader = (value) => {
		const match = /^(.*?)\s*<([^<>]+)>\s*$/.exec(value || '');
		return match && match[1] ? { name: match[1], address: match[2] } : null;
	};

	// roving tabindex options use tabindex -1, so focus lands on the selected option
	const stepFocusSelector =
		'button:not([disabled]):not([tabindex="-1"]):not([data-tooltip-trigger]), input:not([disabled]):not([tabindex="-1"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"]):not([data-tooltip-trigger])';

	// after a step change, start the modal body at the top; step 1 focuses its
	// first field, later steps focus the step itself so nothing looks preselected
	const focusStep = () => {
		setTimeout(() => {
			const currentStepContainer = document.querySelector(`#step-${currentStep}`);
			if (!currentStepContainer) {
				return;
			}
			const scroller =
				currentStepContainer.closest('.modal-body') ??
				currentStepContainer.closest('.overflow-y-auto');
			if (scroller) {
				scroller.scrollTop = 0;
			}
			if (currentStep > 1 && currentStepContainer instanceof HTMLElement) {
				currentStepContainer.setAttribute('tabindex', '-1');
				currentStepContainer.style.outline = 'none';
				currentStepContainer.focus({ preventScroll: true });
				return;
			}
			const firstFocusable = currentStepContainer.querySelector(stepFocusSelector);
			if (firstFocusable && firstFocusable instanceof HTMLElement) {
				firstFocusable.focus({ preventScroll: true });
			}
		}, 0);
	};

	const nextStep = async () => {
		if (await validateCurrentStep()) {
			currentStep = Math.min(currentStep + 1, campaignSteps.length);
			modalError = '';
			await tick();
			focusStep();
		}
	};

	const previousStep = async () => {
		currentStep = Math.max(currentStep - 1, 1);
		await tick();
		focusStep();
	};

	const validateCurrentStep = async () => {
		switch (currentStep) {
			case 1:
				return await validateBasicInfo();
			case 2:
				return validateRecipients();
			case 3:
				return validateSchedule();
			case 4:
				return validateMisc();
			default:
				return true;
		}
	};

	const checkCurrentStepValidity = () => {
		/** @type {NodeListOf<HTMLInputElement>} */
		const currentStepElements = document.querySelectorAll(
			`[id="step-${currentStep}"] input:not([type="hidden"]), [id="step-${currentStep}"] select`
		);
		for (let i = 0; i < currentStepElements.length; i++) {
			const element = currentStepElements[i];
			if (!element.checkValidity()) {
				element.reportValidity();
				return false;
			}
		}
		return true;
	};

	const validateBasicInfo = async () => {
		if (!checkCurrentStepValidity()) {
			return false;
		}
		if (!checkTemplatePool([templatePoolError])) {
			return false;
		}

		// check if campaign name exists
		if (formValues.name?.length) {
			isValidatingName = true;
			try {
				const nameExists = await campaignNameExists(formValues.name);
				if (nameExists) {
					/** @type {HTMLInputElement} */
					const ele = document.querySelector('#campaignName');
					if (ele) {
						ele.setCustomValidity('Name is used by another campaign');
						ele.reportValidity();
					}
					return false;
				}
			} finally {
				isValidatingName = false;
			}
		}

		return true;
	};

	const validateRecipients = () => {
		languageErrors = {};
		const languageError = languageRoutingError();
		if (languageError) {
			languageErrors = languageError;
			return false;
		}
		return checkCurrentStepValidity();
	};

	const validateSchedule = () => {
		// select and clear all previous messages
		/** @type {NodeListOf<HTMLInputElement>} */
		const currentStepElements = document.querySelectorAll(
			`[id="step-${currentStep}"] input:not([type="hidden"]), [id="step-${currentStep}"] select`
		);
		for (let i = 0; i < currentStepElements.length; i++) {
			const element = currentStepElements[i];
			element.setCustomValidity('');
		}
		if (!checkTemplatePool([anonymousPoolError, anonymousLanguagesError])) {
			return false;
		}
		return checkCurrentStepValidity();
	};

	const validateMisc = () => {
		if (!checkTemplatePool([anonymousPoolError, anonymousLanguagesError])) {
			return false;
		}
		// validate that deny page is selected if evasion page or filtering is used
		if (formValues.evasionPageValue && !formValues.denyPageValue) {
			modalError = 'Deny page is required when using an evasion page';
			return false;
		}
		if (allowDenyType !== 'none' && !formValues.denyPageValue) {
			modalError = 'Deny page is required when using filtering';
			return false;
		}
		return checkCurrentStepValidity();
	};

	// the campaigns table shows each campaign's template name, so templates are loaded
	// on every table refresh; the heavier group counts and allow/deny lists are not
	const refreshTemplates = async () => {
		const templates = await fetchAllRows((options) => {
			return api.campaignTemplate.getAll(options, contextCompanyID, true);
		});
		templateMap = BiMap.FromArrayOfObjects(templates);
		templateRowsByID = Object.fromEntries(templates.map((t) => [t.id, t]));
		templateDetailsCache = {};
		languageEmailCache = {};
	};

	// same limit as the server
	const maxPoolTemplates = 50;

	/**
	 * shows the first error from the given checks and returns false when there is one
	 * @param {Array<() => string>} checks
	 */
	const checkTemplatePool = (checks) => {
		const poolError = checks.map((check) => check()).find((e) => e);
		if (poolError) {
			modalError = poolError;
			return false;
		}
		return true;
	};

	// settings the campaign copies from its templates, every pool template must
	// agree on them. defaults mirror the server when a template leaves one unset
	const poolSettingFields = [
		{ label: 'lure URL mode', get: (t) => t.lureURLMode || 'query' },
		{ label: 'lure code algorithm', get: (t) => t.lureCodeAlgo || 'crockford32' },
		{ label: 'lure code length', get: (t) => t.lureCodeLength || 12 },
		{ label: 'training setting', get: (t) => !!t.isTraining }
	];

	/** @returns {string} empty when every picked template is still available */
	const missingTemplateError = () => {
		const missing = formValues.templates.find((name) => !templateMap.byValue(name));
		return missing ? `Template '${missing}' is no longer available, remove it.` : '';
	};

	/** @returns {string} empty when the picked templates can share one campaign */
	const templatePoolError = () => {
		const names = formValues.templates;
		const missingError = missingTemplateError();
		if (missingError) {
			return missingError;
		}
		if (names.length > maxPoolTemplates) {
			return `A campaign can not have more than ${maxPoolTemplates} templates.`;
		}
		const rows = names.map((name) => templateRowsByID[templateMap.byValue(name)]);
		if (rows.length < 2 || rows.some((r) => !r)) {
			return '';
		}
		for (const row of rows.slice(1)) {
			const field = poolSettingFields.find((f) => f.get(row) !== f.get(rows[0]));
			if (field) {
				return `All templates must have the same ${field.label}, '${row.name}' differs from '${rows[0].name}'.`;
			}
		}
		return '';
	};

	/** @returns {string} empty unless an anonymous self managed campaign has a pool */
	const anonymousPoolError = () => {
		if (
			formValues.isAnonymous &&
			scheduleType === 'self-managed' &&
			formValues.templates.length > 1
		) {
			return 'An anonymous self managed campaign can use only one template.';
		}
		return '';
	};

	/** @returns {string} empty unless an anonymous self managed campaign routes to several languages */
	const anonymousLanguagesError = () =>
		formValues.isAnonymous && selfManagedLanguages ? oneLanguageOnlyText : '';

	// the template language and the language rows of a template list row, null
	// when the row does not carry them
	const languageInfoOf = (row) =>
		row && Array.isArray(row.languages)
			? { name: row.name, language: row.language || '', languages: row.languages }
			: null;
	let poolIDs = $derived(
		formValues.templates.map((name) => templateMap.byValue(name)).filter(Boolean)
	);
	let poolInfos = $derived(poolIDs.map((id) => poolTemplateLanguages[id]).filter(Boolean));
	// true when the languages of every pool template are known
	let poolInfosKnown = $derived(poolInfos.length > 0 && poolInfos.length === poolIDs.length);
	// the languages every pool template can send, in the order of the fixed list
	let poolLanguages = $derived(poolInfosKnown ? commonLanguages(poolInfos) : []);
	// Language by shows once a pool template has more languages, or when it is set
	let showLanguageBy = $derived(!!formValues.languageRouteBy || poolInfos.some(hasLanguageRows));
	// what recipients get with Language by None on a pool with languages
	let poolMainLanguage = $derived(poolInfosKnown ? sharedMainLanguage(poolInfos) : '');
	let languageErrorValues = '';
	// the codes Language by can pick: the default and every route
	let routedCodes = $derived(
		formValues.languageRouteBy
			? routedCodesOf(formValues.languageDefault, formValues.languageRoutes)
			: []
	);

	/** @returns {Object|null} the Language by error by field, null when it is fine */
	const languageRoutingError = () => {
		const errors = languageRoutingErrors({
			routeBy: formValues.languageRouteBy,
			defaultLanguage: formValues.languageDefault,
			routes: formValues.languageRoutes,
			templates: poolInfos,
			oneLanguageOnly: anonymousSelfManaged
		});
		return Object.keys(errors).length ? errors : null;
	};

	// the Language by fields of a request. Off sends only the field, which
	// clears the default and the routes.
	const languagePayload = () =>
		formValues.languageRouteBy
			? {
					languageRouteBy: formValues.languageRouteBy,
					languageDefault: formValues.languageDefault,
					languageRoutes: formValues.languageRoutes
				}
			: { languageRouteBy: '' };

	// a server refusal of a Language by field goes to its field on the
	// Recipients step, true when it was one
	const showLanguageRefusal = async (error) => {
		const match = /^(languageRouteBy|languageDefault|languageRoutes): (.+)$/s.exec(
			String(error ?? '')
		);
		if (!match) return false;
		const field = {
			languageRouteBy: 'routeBy',
			languageDefault: 'default',
			languageRoutes: 'routes'
		}[match[1]];
		const text = match[2];
		languageErrors = { [field]: text.charAt(0).toUpperCase() + text.slice(1) };
		modalError = '';
		currentStep = 2;
		await tick();
		focusStep();
		return true;
	};

	// the emails of the pool template languages, for the delivery details. One
	// load per email, a few at a time, cleared when the wizard opens.
	let languageEmailCache = {};
	const languageEmailQueue = [];
	let languageEmailsLoading = 0;
	const languageEmailLimit = 4;
	const nextLanguageEmails = () => {
		while (languageEmailsLoading < languageEmailLimit && languageEmailQueue.length) {
			const load = languageEmailQueue.shift();
			languageEmailsLoading++;
			load().finally(() => {
				languageEmailsLoading--;
				nextLanguageEmails();
			});
		}
	};
	const getLanguageEmail = (emailID) => {
		if (!emailID) return Promise.resolve(null);
		if (!languageEmailCache[emailID]) {
			const cache = languageEmailCache;
			const pending = new Promise((resolve, reject) => {
				languageEmailQueue.push(() =>
					api.email
						.getByID(emailID)
						.then((res) => {
							if (!res.success) throw new Error(res.error);
							resolve(res.data);
						})
						.catch((e) => {
							// a failed load is tried again on the next render
							if (cache[emailID] === pending) delete cache[emailID];
							reject(e);
						})
				);
				nextLanguageEmails();
			});
			cache[emailID] = pending;
		}
		return languageEmailCache[emailID];
	};
	// the languages the campaign sends, default first, then by name, with how
	// many recipients of the picked groups get each when that is known.
	// Languages no recipient gets are left out.
	let reviewLanguages = $derived(
		formValues.languageRouteBy
			? sentLanguages(
					formValues.languageDefault,
					formValues.languageRoutes,
					lateScheduleEnabled ? null : languageCounts,
					formValues.languageRouteBy === LANGUAGE_FIELD ? poolLanguages : null
				)
			: []
	);
	let reviewLanguageText = $derived(sentLanguagesText(reviewLanguages));
	// the languages of a pool template the campaign sends, the main language
	// with the template's own email and the others with their email ids
	const deliveryLanguagesOf = (templateName, _languages, _infos) => {
		const info = poolTemplateLanguages[templateMap.byValue(templateName)];
		if (!info) return [];
		return reviewLanguages.map(({ code }) => ({
			code,
			main: code === info.language,
			emailID: info.languages.find((l) => l.language === code)?.emailID ?? null
		}));
	};

	const refreshCampaignDependencyData = async () => {
		await refreshTemplates();

		let recipientGroups = await fetchAllRows((options) => {
			return api.recipient.getAllGroups(options, contextCompanyID);
		});
		recipientGroups = recipientGroups
			.filter((group) => group.isDynamic || group.recipientCount)
			.map((group) => {
				// dynamic groups show their count or "dynamic" if count is unavailable
				const countLabel = group.isDynamic
					? group.recipientCount != null
						? group.recipientCount
						: 'dynamic'
					: group.recipientCount;
				group.name = group.name + ` (${countLabel})`;
				return group;
			});
		recipientGroupsByID = recipientGroups.reduce((acc, group) => {
			acc[group.id] = group;
			return acc;
		}, {});
		recipientGroupMap = BiMap.FromArrayOfObjects(recipientGroups);

		// All features now available - no edition restrictions
		allAllowDeny = await fetchAllRows((options) => {
			return api.allowDeny.getAllOverview(options, contextCompanyID);
		});

		denyPages = await fetchAllRows((options) => {
			return api.page.getAll(options, contextCompanyID);
		});
		denyPageMap = BiMap.FromArrayOfObjects(denyPages);
		setAllowDenyType(allAllowDeny);

		const webhooks = await fetchAllRows((options) => {
			return api.webhook.getAll(options, contextCompanyID);
		});
		webhookMap = BiMap.FromArrayOfObjects(webhooks);

		// load scripts only when the feature is enabled; the endpoint returns
		// 404 when disabled, in which case the scripts UI stays hidden.
		try {
			const res = await api.script.getAll({}, contextCompanyID);
			if (res.success) {
				scriptsEnabled = true;
				const scripts = await fetchAllRows((options) => {
					return api.script.getAll(options, contextCompanyID);
				});
				scriptMap = BiMap.FromArrayOfObjects(scripts);
			}
		} catch (e) {
			scriptsEnabled = false;
		}
	};

	// Parse a YYYY-MM-DD string as local midnight, not UTC midnight.
	// new Date("2026-05-20") is UTC 00:00 which is the *previous* day in negative-offset timezones.
	// Adding T00:00:00 (no offset) forces the spec to treat it as local time instead.
	const parseLocalDate = (dateStr) => new Date(dateStr + 'T00:00:00');

	const setAllowDenyType = (allowDenyEntries) => {
		let filteredEntries = [];
		switch (allowDenyType) {
			case 'allow':
				filteredEntries = allowDenyEntries.filter((entry) => entry.allowed);
				break;
			case 'deny':
				filteredEntries = allowDenyEntries.filter((entry) => !entry.allowed);
				break;
			case 'none':
				filteredEntries = allowDenyEntries;
				break;
		}
		allowDenyMap = BiMap.FromArrayOfObjects(filteredEntries);
	};

	const refreshCampaigns = async (useTableLoading = true) => {
		try {
			if (useTableLoading) {
				isTableLoading = true;
			}
			selection.clear();
			campaigns = await getCampaigns();
			// the table needs template names; the heavier recipient group counts and
			// allow/deny lists are only needed by the create/update/copy modals, which
			// load them via refreshCampaignDependencyData when opened
			await refreshTemplates();
		} catch (e) {
			addToast('Failed to load campaigns', 'Error');
			console.error('Failed to load campaigns', e);
		} finally {
			if (useTableLoading) {
				isTableLoading = false;
			}
		}
	};

	const getCampaign = async (id) => {
		try {
			showIsLoading();
			const res = await api.campaign.getByID(id);
			if (!res.success) {
				throw res.error;
			}
			return res.data;
		} catch (e) {
			addToast('Failed to load campaign', 'Error');
			console.error('failed to load campaign', e);
		} finally {
			hideIsLoading();
		}
	};

	const getCampaigns = async () => {
		try {
			const options = {
				...tableURLParams,
				includeTest: includeTestCampaigns
			};
			const res = await api.campaign.getAll(options, contextCompanyID);
			if (!res.success) {
				throw res.error;
			}
			campaignsHasNextPage = res.data.hasNextPage;
			return res.data.rows;
		} catch (e) {
			addToast('Failed to load campaigns', 'Error');
			console.error('Failed to load campaigns', e);
		}
	};

	const save = async () => {
		if (scheduleType === 'schedule' && (!dailySlotData || dailySlotData.error)) {
			modalError = dailySlotData?.error ?? 'Choose the delivery dates, days and hours.';
			return;
		}
		const slotData = scheduleType === 'schedule' ? dailySlotData : null;
		const recipientGroupIDs = formValues.recipientGroups.map((name) =>
			recipientGroupMap.byValue(name)
		);
		const allowDenyIDs = formValues.allowDeny.map((name) => allowDenyMap.byValue(name));
		// selection order is kept, the first template is the primary one
		const missingError = missingTemplateError();
		if (missingError) {
			modalError = missingError;
			return;
		}
		const templateIDs = formValues.templates.map((name) => templateMap.byValue(name));

		try {
			const sendStartAtUTC = formValues.sendStartAt
				? new Date(formValues.sendStartAt).toISOString()
				: null;
			const sendEndAtUTC = formValues.sendEndAt
				? new Date(formValues.sendEndAt).toISOString()
				: null;
			const closeAtUTC = formValues.closeAt ? new Date(formValues.closeAt).toISOString() : null;
			const anonymizeAtUTC = formValues.anonymizeAt
				? new Date(formValues.anonymizeAt).toISOString()
				: null;
			const dataAnonymizeAtUTC = formValues.dataAnonymizeAt
				? new Date(formValues.dataAnonymizeAt).toISOString()
				: null;
			const scheduleAtUTC = formValues.scheduleAt
				? new Date(formValues.scheduleAt).toISOString()
				: null;

			const res = await api.campaign.create({
				name: formValues.name,
				companyID: contextCompanyID,
				templateID: templateIDs[0],
				templateIDs: templateIDs,
				templateMixBy: templateMixBy.byKey(formValues.templateMixBy) || 'department',
				...languagePayload(),
				sendStartAt: sendStartAtUTC,
				sendEndAt: sendEndAtUTC,
				sortField: sortField.byKey(formValues.sortField),
				sortOrder: sortOrder.byKey(formValues.sortOrder),
				closeAt: closeAtUTC,
				anonymizeAt: anonymizeAtUTC,
				dataAnonymizeAt: dataAnonymizeAtUTC,
				saveSubmittedData: formValues.isAnonymous ? false : formValues.saveSubmittedData,
				saveBrowserMetadata: formValues.isAnonymous ? false : formValues.saveBrowserMetadata,
				isAnonymous: formValues.isAnonymous,
				isTest: formValues.isTest,
				obfuscate: formValues.obfuscate,
				recipientGroupIDs: recipientGroupIDs,
				allowDenyIDs: allowDenyIDs,
				denyPageID: denyPageMap.byValueOrNull(formValues.denyPageValue),
				evasionPageID: denyPageMap.byValueOrNull(formValues.evasionPageValue),
				constraintWeekDays: slotData?.constraintWeekDays ?? null,
				constraintStartTime: slotData?.constraintStartTime ?? null,
				constraintEndTime: slotData?.constraintEndTime ?? null,
				constraintTimeZone: slotData?.constraintTimeZone ?? null,
				webhooks: formValues.webhooks
					.filter((wh) => wh.id)
					.map((wh) => ({
						webhookID: wh.id,
						webhookIncludeData: wh.includeData,
						webhookEvents: webhookEventsToBinary(wh.events)
					})),
				scripts: formValues.scripts
					.filter((a) => a.id)
					.map((a) => ({
						scriptID: a.id,
						scriptIncludeData: a.includeData,
						scriptEvents: webhookEventsToBinary(a.events)
					})),
				jitterMin: formValues.jitterMin !== 0 ? formValues.jitterMin : null,
				jitterMax: formValues.jitterMax !== 0 ? formValues.jitterMax : null,
				scheduleAt: scheduleAtUTC
			});

			if (!res.success) {
				if (await showLanguageRefusal(res.error)) return;
				modalError = res.error;
				return;
			}
			addToast('Campaign created', 'Success');
			closeModal();
			refreshCampaigns();
		} catch (err) {
			addToast('Failed to create campaign', 'Error');
			console.error('failed to create campaign:', err);
		}
	};

	const update = async () => {
		if (scheduleType === 'schedule' && (!dailySlotData || dailySlotData.error)) {
			modalError = dailySlotData?.error ?? 'Choose the delivery dates, days and hours.';
			return;
		}
		const slotData = scheduleType === 'schedule' ? dailySlotData : null;
		const recipientGroupIDs = formValues.recipientGroups.map((name) =>
			recipientGroupMap.byValue(name)
		);
		const allowDenyIDs = formValues.allowDeny.map((name) => allowDenyMap.byValue(name));
		// selection order is kept, the first template is the primary one
		const missingError = missingTemplateError();
		if (missingError) {
			modalError = missingError;
			return;
		}
		const templateIDs = formValues.templates.map((name) => templateMap.byValue(name));

		try {
			const sendStartAtUTC = formValues.sendStartAt
				? new Date(formValues.sendStartAt).toISOString()
				: null;
			const sendEndAtUTC = formValues.sendEndAt
				? new Date(formValues.sendEndAt).toISOString()
				: null;
			const closeAtUTC = formValues.closeAt ? new Date(formValues.closeAt).toISOString() : null;
			const anonymizeAtUTC = formValues.anonymizeAt
				? new Date(formValues.anonymizeAt).toISOString()
				: null;
			const dataAnonymizeAtUTC = formValues.dataAnonymizeAt
				? new Date(formValues.dataAnonymizeAt).toISOString()
				: null;
			const scheduleAtUTC = formValues.scheduleAt
				? new Date(formValues.scheduleAt).toISOString()
				: null;

			const res = await api.campaign.update({
				id: formValues.id,
				name: formValues.name,
				templateID: templateIDs[0],
				templateIDs: templateIDs,
				templateMixBy: templateMixBy.byKey(formValues.templateMixBy) || 'department',
				...languagePayload(),
				sortField: sortField.byKey(formValues.sortField),
				sortOrder: sortOrder.byKey(formValues.sortOrder),
				sendStartAt: sendStartAtUTC,
				saveSubmittedData: formValues.isAnonymous ? false : formValues.saveSubmittedData,
				saveBrowserMetadata: formValues.isAnonymous ? false : formValues.saveBrowserMetadata,
				isAnonymous: formValues.isAnonymous,
				isTest: formValues.isTest,
				obfuscate: formValues.obfuscate,
				constraintWeekDays: slotData?.constraintWeekDays ?? null,
				constraintStartTime: slotData?.constraintStartTime ?? null,
				constraintEndTime: slotData?.constraintEndTime ?? null,
				constraintTimeZone: slotData?.constraintTimeZone ?? null,
				sendEndAt: sendEndAtUTC,
				closeAt: closeAtUTC,
				anonymizeAt: anonymizeAtUTC,
				dataAnonymizeAt: dataAnonymizeAtUTC,
				recipientGroupIDs: recipientGroupIDs,
				allowDenyIDs: allowDenyIDs,
				denyPageID: denyPageMap.byValueOrNull(formValues.denyPageValue),
				evasionPageID: denyPageMap.byValueOrNull(formValues.evasionPageValue),
				webhooks: formValues.webhooks
					.filter((wh) => wh.id)
					.map((wh) => ({
						webhookID: wh.id,
						webhookIncludeData: wh.includeData,
						webhookEvents: webhookEventsToBinary(wh.events)
					})),
				scripts: formValues.scripts
					.filter((a) => a.id)
					.map((a) => ({
						scriptID: a.id,
						scriptIncludeData: a.includeData,
						scriptEvents: webhookEventsToBinary(a.events)
					})),
				jitterMin: formValues.jitterMin !== 0 ? formValues.jitterMin : null,
				jitterMax: formValues.jitterMax !== 0 ? formValues.jitterMax : null,
				scheduleAt: scheduleAtUTC
			});

			if (!res.success) {
				if (await showLanguageRefusal(res.error)) return;
				modalError = res.error;
				return;
			}
			addToast('Campaign updated', 'Success');
			closeModal();
			refreshCampaigns();
		} catch (e) {
			addToast('Failed to update campaign', 'Error');
			console.error('failed to update campaign', e);
		}
	};

	const onSubmit = async () => {
		if (!checkTemplatePool([templatePoolError, anonymousPoolError, anonymousLanguagesError])) {
			return;
		}
		if (!validateAllSteps()) {
			addToast('Please review all sections before submitting', 'Error');
			return;
		}

		try {
			isSubmitting = true;
			if (modalMode === 'create' || modalMode === 'copy') {
				await save();
			} else if (modalMode === 'update') {
				await update();
			} else {
				throw new Error('Invalid modal mode', modalMode);
			}
		} finally {
			isSubmitting = false;
		}
	};

	const validateAllSteps = () => {
		return validateBasicInfo() && validateRecipients() && validateSchedule() && validateMisc();
	};

	const onClickViewCampaign = (id) => {
		goto(`/campaign/${id}`);
	};

	const openDeleteAlert = (campaign) => {
		isDeleteAlertVisible = true;
		deleteValues.id = campaign.id;
		deleteValues.name = campaign.name;
	};

	const openClearDeviceCodesAlert = (campaign) => {
		isClearDeviceCodesAlertVisible = true;
		clearDeviceCodesValues.id = campaign.id;
		clearDeviceCodesValues.name = campaign.name;
	};

	/** @param {string} id */
	const onClickClearDeviceCodes = async (id) => {
		try {
			const res = await api.campaign.deleteDeviceCodes(id);
			if (res.success) {
				addToast('Device codes cleared', 'Success');
			} else {
				addToast('Failed to clear device codes', 'Error');
			}
			return res;
		} catch (e) {
			addToast('Failed to clear device codes', 'Error');
			console.error('failed to clear device codes:', e);
		}
	};

	const onClickDelete = async (id) => {
		const action = api.campaign.delete(id);
		console.log(action);
		action
			.then((res) => {
				if (res.success) {
					refreshCampaigns();
					return;
				}
				throw res.error;
			})
			.catch((e) => {
				console.error('failed to delete campaign:', e);
			});
		return action;
	};

	/** @param {string} name */
	const campaignNameExists = async (name) => {
		if (!name?.length) return false;

		try {
			const res = await api.campaign.getByName(name, contextCompanyID);
			if (
				res.data &&
				(modalMode === 'create' || modalMode === 'copy' || res.data.id !== formValues.id)
			) {
				return true;
			}
			return false;
		} catch (e) {
			addToast('Failed to check if campaign name is used', 'Error');
			console.error('Failed to check if campaign name is used', e);
			return false;
		}
	};

	const openCreateModal = async () => {
		try {
			showIsLoading();
			modalMode = 'create';
			currentStep = 1;
			const [, defaults] = await Promise.all([
				refreshCampaignDependencyData(),
				fetchCampaignDefaults()
			]);
			resetFormValues();
			campaignDefaults = defaults;
			if (defaults?.isAnonymous != null) {
				formValues.isAnonymous = defaults.isAnonymous;
			}
			if (defaults?.saveSubmittedData != null) {
				formValues.saveSubmittedData = defaults.saveSubmittedData;
			}
			followDateDefaults();
			isModalVisible = true;
		} finally {
			hideIsLoading();
		}
	};

	const resetFormValues = () => {
		languageKept = {};
		languageCounts = null;
		missingPoolTemplates = [];
		languageErrors = {};
		formValues = {
			name: null,
			sendStartAt: null,
			sendEndAt: null,
			scheduledStartAt: null,
			scheduledEndAt: null,
			closeAt: null,
			anonymizeAt: null,
			dataAnonymizeAt: null,
			templates: [],
			templateMixBy: defaultTemplateMixBy,
			languageRouteBy: '',
			languageDefault: '',
			languageRoutes: valueMap(),
			sortField: defaultSendField,
			sortOrder: defaultSendOrder,
			recipientGroups: [],
			allowDeny: [],
			denyPageValue: null,
			evasionPageValue: null,
			constraintWeekDays: [],
			contraintStartTime: null,
			contraintEndTime: null,
			constraintTimeZone: browserTimeZone(),
			saveSubmittedData: true,
			saveBrowserMetadata: false,
			isAnonymous: false,
			isTest: false,
			obfuscate: false,
			selectedCount: 0,
			webhooks: [],
			scripts: [],
			jitterMin: 0,
			jitterMax: 0
		};
		scheduleType = 'basic';
		allowDenyType = 'none';
		spreadOption = SPREAD_MANUAL;
		modalError = '';
		showAdvancedOptionsStep3 = false;
		showAdvancedOptionsStep4 = false;
		lateScheduleAutoSelected = false;
		prevLateScheduleEligible = false;
		campaignDefaults = null;
		followsDefault = { closeAt: false, anonymizeAt: false, dataAnonymizeAt: false };
	};

	const onChangeScheduleType = () => {
		formValues.scheduledStartAt = null;
		formValues.scheduledEndAt = null;
		formValues.constraintWeekDays = [];
		formValues.contraintStartTime = null;
		formValues.contraintEndTime = null;
		formValues.sendStartAt = null;
		formValues.sendEndAt = null;
		lateScheduleEnabled = false;
		formValues.scheduleAt = null;
		// allow the SCIM default to re-apply for the newly chosen schedule type
		lateScheduleAutoSelected = false;
		prevLateScheduleEligible = false;
	};

	const onChangeAllowDenyType = () => {
		formValues.allowDeny = [];
		setAllowDenyType(allAllowDeny);
	};

	const closeModal = () => {
		modalMode = null;
		isModalVisible = false;
		currentStep = 1;
		isValidatingName = false;
		if (form) form.reset();
		resetFormValues();
	};

	const openUpdateModal = async (id) => {
		modalMode = 'update';
		currentStep = 1;
		try {
			showIsLoading();
			const campaign = await getCampaign(id);
			const jit = campaignUpdateDisabledAndTitle(campaign);
			if (jit.disabled) {
				// show specific message based on the reason
				addToast(jit.title || 'Campaign can not be edited', 'Info');
				refreshCampaigns();
				return;
			}
			await refreshCampaignDependencyData();
			assignCampaign(campaign);
			// saved dates are kept as they are, defaults only fill new campaigns
			campaignDefaults = null;
			followsDefault = { closeAt: false, anonymizeAt: false, dataAnonymizeAt: false };
			isModalVisible = true;
		} catch (e) {
			addToast('Failed to load campaign', 'Error');
			console.error('failed to load campaign', e);
		} finally {
			hideIsLoading();
		}
	};

	const openCopyModal = async (id) => {
		modalMode = 'copy';
		currentStep = 1;
		try {
			showIsLoading();
			const campaign = await getCampaign(id);
			const [, defaults] = await Promise.all([
				refreshCampaignDependencyData(),
				fetchCampaignDefaults()
			]);
			assignCampaign(campaign, true);
			// a copy keeps the choices of the source campaign, only its emptied
			// dates take the defaults
			campaignDefaults = defaults;
			followDateDefaults();
			isModalVisible = true;
		} finally {
			hideIsLoading();
		}
	};

	const assignCampaign = (campaign, copyMode = false) => {
		languageKept = {};
		// pool templates that are deleted or no longer usable are not in templateMap.
		// they are named in step 1 so they are never dropped from the pool unnoticed
		const poolIDs = campaign.templateIDs?.length ? campaign.templateIDs : [campaign.templateID];
		missingPoolTemplates = poolIDs
			.filter((id) => id && !templateMap.byKey(id))
			.map((id) => campaign.templates?.find((t) => t.id === id)?.name)
			.filter(Boolean);
		if (campaign.constraintWeekDays) {
			scheduleType = 'schedule';
		}
		const localSlots = dailySlotsFromCampaign(campaign);

		formValues = {
			...formValues,
			id: campaign.id,
			name: copyMode ? `${campaign.name} (Copy)` : campaign.name,
			sortField: sortField.byValue(campaign.sortField),
			sortOrder: sortOrder.byValue(campaign.sortOrder),
			// empty or missing means department
			templateMixBy: templateMixBy.byValue(campaign.templateMixBy) || defaultTemplateMixBy,
			languageRouteBy: campaign.languageRouteBy || '',
			languageDefault: campaign.languageRouteBy ? campaign.languageDefault || '' : '',
			languageRoutes: valueMap(campaign.languageRouteBy ? campaign.languageRoutes : null),
			sendStartAt: copyMode ? null : campaign.sendStartAt,
			sendEndAt: copyMode ? null : campaign.sendEndAt,
			scheduledStartAt: copyMode
				? null
				: (localSlots?.startDate ??
					(campaign.sendStartAt ? local_yyyy_mm_dd(new Date(campaign.sendStartAt)) : null)),
			scheduledEndAt: copyMode
				? null
				: (localSlots?.endDate ??
					(campaign.sendEndAt ? local_yyyy_mm_dd(new Date(campaign.sendEndAt)) : null)),
			scheduleAt: copyMode ? null : (campaign.scheduleAt ?? null),
			constraintWeekDays: copyMode ? [] : (localSlots?.weekDays ?? []),
			contraintStartTime: copyMode ? null : (localSlots?.startTime ?? null),
			contraintEndTime: copyMode ? null : (localSlots?.endTime ?? null),
			constraintTimeZone: copyMode
				? browserTimeZone()
				: (localSlots?.timeZone ?? browserTimeZone()),
			closeAt: copyMode ? null : campaign.closeAt,
			anonymizeAt: copyMode ? null : campaign.anonymizeAt,
			dataAnonymizeAt: copyMode ? null : campaign.dataAnonymizeAt,
			saveSubmittedData: campaign.saveSubmittedData,
			saveBrowserMetadata: campaign.saveBrowserMetadata ?? false,
			isAnonymous: campaign.isAnonymous ?? false,
			isTest: campaign.isTest,
			obfuscate: campaign.obfuscate || false,
			// rows from before template pools have only templateID
			templates: (campaign.templateIDs?.length ? campaign.templateIDs : [campaign.templateID])
				.map((id) => templateMap.byKey(id))
				.filter(Boolean),
			webhooks: (() => {
				// handle new webhooks array format
				if (campaign.webhooks && campaign.webhooks.length > 0) {
					return campaign.webhooks.map((wh) => ({
						id: wh.webhookID,
						includeData: wh.webhookIncludeData ?? 'full',
						events: webhookEventsFromBinary(wh.webhookEvents ?? 0)
					}));
				}
				// handle old single webhook format (backward compatibility)
				if (campaign.webhookID) {
					return [
						{
							id: campaign.webhookID,
							includeData: campaign.webhookIncludeData ?? 'full',
							events: webhookEventsFromBinary(campaign.webhookEvents ?? 0)
						}
					];
				}
				// no webhooks
				return [];
			})(),
			scripts: (() => {
				if (campaign.scripts && campaign.scripts.length > 0) {
					return campaign.scripts.map((a) => ({
						id: a.scriptID,
						includeData: a.scriptIncludeData ?? 'full',
						events: webhookEventsFromBinary(a.scriptEvents ?? 0)
					}));
				}
				return [];
			})()
		};

		if (copyMode) {
			// reset recipient groups when copying
			formValues.recipientGroups = [];
			formValues.selectedCount = 0;
		} else {
			formValues.recipientGroups = campaign.recipientGroupIDs.map((id) =>
				recipientGroupMap.byKey(id)
			);
			formValues.selectedCount = formValues.recipientGroups.reduce((acc, label) => {
				if (!label) return acc;
				const id = recipientGroupMap.byValue(label);
				const group = recipientGroupsByID[id];
				if (!group) return acc;
				return acc + (group.recipientCount ?? 0);
			}, 0);
		}

		if (!formValues.sendStartAt && !formValues.sendEndAt) {
			scheduleType = 'self-managed';
		}

		// reset schedule type to basic when copying since delivery times are cleared
		if (copyMode) {
			scheduleType = 'basic';
		}

		if (campaign.allowDeny.length > 0) {
			allowDenyType = campaign.allowDeny[0].allowed ? 'allow' : 'deny';
		} else {
			allowDenyType = 'none';
		}
		setAllowDenyType(allAllowDeny);
		formValues.allowDeny = campaign.allowDeny.map((allowDeny) => allowDenyMap.byKey(allowDeny.id));

		if (campaign.denyPage) {
			formValues.denyPageValue = campaign.denyPage.name;
		}

		// set advanced options visibility based on campaign configuration
		lateScheduleEnabled = !!campaign.scheduleAt;
		showAdvancedOptionsStep3 = !!(campaign.closeAt || campaign.anonymizeAt || campaign.scheduleAt);

		showAdvancedOptionsStep4 = !!(
			campaign.webhookID ||
			campaign.webhooks?.length ||
			campaign.scripts?.length ||
			campaign.denyPage ||
			campaign.evasionPage ||
			campaign.allowDeny?.length ||
			campaign.obfuscate
		);

		if (campaign.evasionPage) {
			formValues.evasionPageValue = campaign.evasionPage.name;
		}
	};

	/*
	const onClickSendImmediately = () => {
		formValues.sendStartAt = new Date().toISOString();
		formValues.sendEndAt = new Date().toISOString();
		spreadOption = SPREAD_IMMEDIATE;
	};
	 */

	const onAddReceipientGroup = async (group) => {
		const groupLabel = recipientGroupMap.byValue(group);
		const groupData = recipientGroupsByID[groupLabel];
		formValues.selectedCount += groupData.recipientCount;
		refreshEndTimeBySendSpread();
		// load recipients for preview
		await loadRecipientsForGroup(groupLabel);
	};

	const onRemoveReceipientGroup = (group) => {
		const groupLabel = recipientGroupMap.byValue(group);
		const groupData = recipientGroupsByID[groupLabel];
		formValues.selectedCount -= groupData.recipientCount;
		refreshEndTimeBySendSpread();
		// remove recipients from cache (groupLabel is actually the ID)
		delete recipientGroupRecipients[groupLabel];
	};

	const loadRecipientsForGroup = async (groupID) => {
		console.log('loadRecipientsForGroup called with groupID:', groupID);

		// skip if already loaded
		if (recipientGroupRecipients[groupID]) {
			console.log('recipients already loaded for group:', groupID);
			return;
		}

		try {
			console.log('fetching recipients for group:', groupID);
			const res = await api.recipient.getAllByGroupID(groupID, { perPage: 1000 });
			console.log('api response:', res);

			if (res.success && res.data?.rows) {
				console.log('successfully loaded', res.data.rows.length, 'recipients for group:', groupID);
				recipientGroupRecipients[groupID] = res.data.rows;
				// trigger reactivity
				recipientGroupRecipients = { ...recipientGroupRecipients };
			} else {
				console.warn('api call succeeded but no data returned for group:', groupID);
				recipientGroupRecipients[groupID] = [];
			}
		} catch (error) {
			console.error('failed to load recipients for group:', groupID, error);
			recipientGroupRecipients[groupID] = [];
		}
	};

	const loadAllSelectedRecipients = async () => {
		console.log('loadAllSelectedRecipients called for groups:', formValues.recipientGroups);

		// load recipients for all selected groups
		const promises = formValues.recipientGroups.map((groupName) => {
			const groupID = recipientGroupMap.byValue(groupName);
			console.log('mapping groupName to groupID:', groupName, '=>', groupID);
			return loadRecipientsForGroup(groupID);
		});
		await Promise.all(promises);

		console.log('all recipients loaded:', recipientGroupRecipients);
	};

	// only Time Box derives the end from the spread; without an argument the
	// current spread option is used, and Manual leaves the end as it is
	const refreshEndTimeBySendSpread = (milliseconds = getSpreadMilliseconds(spreadOption)) => {
		if (scheduleType !== 'basic' || milliseconds === null || milliseconds === undefined) return;
		if (formValues.selectedCount === 0 || !formValues.sendStartAt) return;

		const startDate = new Date(formValues.sendStartAt);
		if (milliseconds === 0) {
			formValues.sendEndAt = formValues.sendStartAt;
		} else {
			formValues.sendEndAt = new Date(
				startDate.getTime() + (formValues.selectedCount - 1) * milliseconds
			).toISOString();
		}
	};

	const weekDaysAvailableBetween = (start, end) => {
		if (!start || !end) return [];

		const startDate = parseLocalDate(start);
		const endDate = parseLocalDate(end);
		const daysInRange = new Set();

		for (let date = new Date(startDate); date <= endDate; date.setDate(date.getDate() + 1)) {
			daysInRange.add(date.getDay());
		}

		return Array.from(daysInRange).sort((a, b) => a - b);
	};

	const validateConstraintTimes = (element) => {
		if (!formValues.contraintStartTime || !formValues.contraintEndTime) return;

		if (isTimeLarger(formValues.contraintStartTime, formValues.contraintEndTime)) {
			element.setCustomValidity('Start time must be before end time');
		} else {
			element.setCustomValidity('');
		}
		element.reportValidity();
	};

	// webhook helper functions
	const addWebhook = () => {
		formValues.webhooks = [
			...formValues.webhooks,
			{
				id: null,
				includeData: 'full',
				events: [...webhookEventOptions] // all events by default
			}
		];
	};

	const removeWebhook = (index) => {
		formValues.webhooks = formValues.webhooks.filter((_, i) => i !== index);
	};

	const toggleWebhookEvent = (webhookIndex, eventValue) => {
		const webhook = formValues.webhooks[webhookIndex];
		const isSelected = webhook.events.includes(eventValue);

		if (isSelected) {
			// prevent unselecting the last item
			if (webhook.events.length > 1) {
				webhook.events = webhook.events.filter((e) => e !== eventValue);
			}
		} else {
			webhook.events = [...webhook.events, eventValue];
		}
		formValues.webhooks = [...formValues.webhooks]; // trigger reactivity
	};

	// script helper functions, mirroring the webhook ones
	const addScript = () => {
		formValues.scripts = [
			...formValues.scripts,
			{
				id: null,
				includeData: 'full',
				events: [...webhookEventOptions] // all events by default
			}
		];
	};

	const removeScript = (index) => {
		formValues.scripts = formValues.scripts.filter((_, i) => i !== index);
	};

	const toggleScriptEvent = (scriptIndex, eventValue) => {
		const script = formValues.scripts[scriptIndex];
		const isSelected = script.events.includes(eventValue);

		if (isSelected) {
			// prevent unselecting the last item
			if (script.events.length > 1) {
				script.events = script.events.filter((e) => e !== eventValue);
			}
		} else {
			script.events = [...script.events, eventValue];
		}
		formValues.scripts = [...formValues.scripts]; // trigger reactivity
	};

	// check if user is in the correct context for campaign actions
	const isContextMismatch = (campaign) => {
		const context = appStateService.getContext();

		// if campaign is global (no companyID)
		if (!campaign.companyID) {
			// user must be in global/shared context
			return context.current !== AppStateService.CONTEXT.SHARED;
		}

		// if campaign belongs to a company
		// user must be in that specific company context
		return (
			context.current !== AppStateService.CONTEXT.COMPANY ||
			context.companyID !== campaign.companyID
		);
	};

	const campaignUpdateDisabledAndTitle = (campaign) => {
		// check for context mismatch first
		if (isContextMismatch(campaign)) {
			return {
				disabled: true,
				title: campaign.companyID
					? 'Switch to company view to perform this action'
					: 'Switch to global view to perform this action'
			};
		}

		const c = globalButtonDisabledAttributes(campaign, contextCompanyID);
		if (c?.disabled) {
			return c;
		}

		const now = new Date();
		const fiveMinutesFromNow = new Date(now.getTime() + 5 * 60 * 1000);

		// Check if campaign is closed
		const isClosed = campaign.closedAt != null;

		// Check if less than 5 minutes to start
		const isNearStart =
			campaign.sendStartAt != null && new Date(campaign.sendStartAt) <= fiveMinutesFromNow;

		if (isClosed) {
			return { disabled: true, title: 'Campaign is closed' };
		}

		if (isNearStart) {
			return { disabled: true, title: 'Campaign starts in less than 5 minutes' };
		}

		return { disabled: false, title: '' };
	};

	// the reactions below run in this order, after everything they use is declared

	// the dates that follow a default stay in step with the schedule
	$effect.pre(() => {
		syncDefaultDates(
			campaignDefaults,
			followsDefault,
			formValues.sendStartAt,
			formValues.sendEndAt,
			formValues.closeAt,
			formValues.isAnonymous
		);
	});

	// reset distribution speed to manual when a dynamic group is selected,
	// we don't know the final recipient count so automatic spreading is meaningless
	$effect.pre(() => {
		if (hasDynamicGroup) {
			spreadOption = SPREAD_MANUAL;
		}
	});

	$effect.pre(() => {
		if (scheduleType === 'schedule') {
			const slot = {
				startDate: formValues.scheduledStartAt,
				endDate: formValues.scheduledEndAt,
				weekDays: formValues.constraintWeekDays,
				startTime: formValues.contraintStartTime,
				endTime: formValues.contraintEndTime,
				timeZone: formValues.constraintTimeZone
			};
			const data = dailySlotsPayload(slot);
			dailySlotData = data;
			dailySlotPreview = data && !data.error ? dailySlotWindow(slot) : null;
			const start = data?.sendStartAt ?? null;
			const end = data?.sendEndAt ?? null;
			if (formValues.sendStartAt !== start || formValues.sendEndAt !== end) {
				formValues.sendStartAt = start;
				formValues.sendEndAt = end;
			}
		} else {
			dailySlotPreview = null;
			dailySlotData = null;
		}
	});

	// keep scheduleAt in sync when sendStartAt changes while late scheduling is enabled.
	// if sendStartAt is now within 24h, late scheduling is no longer valid, disable it and clear scheduleAt.
	$effect.pre(() => {
		if (lateScheduleEnabled) {
			if (!formValues.sendStartAt || !lateScheduleAvailable(formValues.sendStartAt)) {
				lateScheduleEnabled = false;
				formValues.scheduleAt = null;
			} else {
				formValues.scheduleAt = new Date(
					new Date(formValues.sendStartAt).getTime() - 24 * 60 * 60 * 1000
				).toISOString();
			}
		}
	});

	// when the company provisions recipients via SCIM, default the scheduling step to
	// late scheduling so the recipient group is resolved at send time (picking up
	// people added or moved in the identity provider after creation) instead of being
	// frozen at creation. Applied once, visibly (the advanced section is expanded) and
	// left overridable, never forced if the admin unchecks it.
	$effect.pre(() => {
		const eligible =
			companyHasScim &&
			(modalMode === 'create' || modalMode === 'copy') &&
			scheduleType !== 'self-managed' &&
			lateScheduleAvailable(formValues.sendStartAt);
		// apply the default only when eligibility flips from false to true (e.g. a valid
		// send start is first chosen, or chosen again after dipping under 24h). Because
		// it fires on the edge and not continuously, a manual uncheck while still
		// eligible is respected instead of being immediately reasserted.
		if (eligible && !prevLateScheduleEligible && !lateScheduleEnabled) {
			showAdvancedOptionsStep3 = true;
			lateScheduleEnabled = true;
			lateScheduleAutoSelected = true;
			// the late schedule block has already run in this update, so set the
			// schedule time here or it stays empty until the next form change
			formValues.scheduleAt = new Date(
				new Date(formValues.sendStartAt).getTime() - 24 * 60 * 60 * 1000
			).toISOString();
		}
		prevLateScheduleEligible = eligible;
	});

	// enable security options when a deny page is set
	$effect.pre(() => {
		if (formValues.denyPageValue && formValues.denyPageValue.trim() !== '') {
			showSecurityOptions = true;
		}
	});

	// clear evasion page and filtering when the deny page is cleared
	$effect.pre(() => {
		if (!formValues.denyPageValue) {
			if (formValues.evasionPageValue) {
				formValues.evasionPageValue = null;
			}
			if (allowDenyType !== 'none') {
				allowDenyType = 'none';
				formValues.allowDeny = [];
			}
		}
	});

	// leaving the review step, or the wizard opening again on step 1, lets the
	// next visit retry a failed fetch
	$effect.pre(() => {
		if (currentStep !== 5) {
			dropFailedTemplateDetails();
		}
	});

	// an error goes once its field changes
	$effect.pre(() => {
		const values = JSON.stringify([
			formValues.languageRouteBy,
			formValues.languageDefault,
			formValues.languageRoutes,
			formValues.templates
		]);
		if (values !== languageErrorValues) {
			languageErrorValues = values;
			languageErrors = {};
		}
	});
</script>

<HeadTitle title="Campaigns" />

<main>
	<div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
		<Headline docSlug="campaigns">Campaigns</Headline>
		<!-- drop the checkbox label padding so the row stays as tall as the headline -->
		<div class="flex flex-wrap items-center gap-x-6 gap-y-2 [&>label]:py-0">
			<CheckboxField
				bind:value={includeTestCampaigns}
				onchange={handleIncludeTestToggleChange}
				id="includeTestCampaigns"
				inline={true}
			>
				Include test campaigns
			</CheckboxField>
			<AutoRefresh
				isLoading={false}
				onRefresh={() => {
					refreshCampaigns(false);
				}}
			/>
		</div>
	</div>
	<BigButton onclick={openCreateModal}>New Campaign</BigButton>
	<BulkActionBar
		count={$selection.size}
		noun="campaign"
		ondelete={() => (isBulkDeleteAlertVisible = true)}
		onclear={() => selection.clear()}
	/>
	<Table
		selectable
		{headerState}
		ontoggleAll={(checked) => selection.setPageSelection(selectablePageIds, checked)}
		columns={[
			{ column: 'Name', size: 'large' },
			{ column: 'Status', size: 'medium' },
			{ column: 'Template', size: 'medium' },
			{ column: 'Send start at', title: 'Delivery start', size: 'medium' },
			{ column: 'Send end at', title: 'Delivery finish', size: 'medium' },
			{ column: 'Close at', size: 'small' }
		]}
		sortable={['Name', 'Template', 'Send start at', 'Send end at', 'Close at']}
		hasData={!!campaigns?.length}
		plural="campaigns"
		hasNextPage={campaignsHasNextPage}
		pagination={tableURLParams}
		isGhost={isTableLoading}
	>
		{#each campaigns as campaign}
			<TableRow>
				{#if showMultiSelect}
					<TableCellCheckbox
						checked={$selection.has(campaign.id)}
						disabled={isRowDisabled(campaign)}
						onchange={() => selection.toggle(campaign.id)}
					/>
				{/if}
				<TableCellLink href={`/campaign/${campaign.id}`} title={campaign.name}>
					{campaign.name}
					{#if campaign.isTest}
						<TestLabel class="ml-2" />
					{/if}
					{#if campaign.isTraining}
						<Tag title="Awareness training" class="ml-2">Training</Tag>
					{/if}
					<!-- the Status column is off screen on phones, so the status shows under the name -->
					{#if campaign.pausedAt && !campaign.closedAt}
						<span class="block sm:hidden mt-1"
							><StatusBadge tone="warning" title="Sending paused">Paused</StatusBadge></span
						>
					{:else if campaign.notableEventName}
						<span class="block sm:hidden mt-1"
							><StatusBadge tone={statusTone(campaign)}
								>{toEvent(campaign.notableEventName).name}</StatusBadge
							></span
						>
					{/if}
				</TableCellLink>
				<TableCell>
					<!-- paused is just another status word like Active or Closed -->
					{#if campaign.pausedAt && !campaign.closedAt}
						<span data-paused-badge
							><StatusBadge tone="warning" title="Sending paused">Paused</StatusBadge></span
						>
					{:else if campaign.notableEventName}
						<span
							><StatusBadge tone={statusTone(campaign)}
								>{toEvent(campaign.notableEventName).name}</StatusBadge
							></span
						>
					{/if}
				</TableCell>
				{#if campaign.templateID}
					{@const poolNames = campaign.templates?.length
						? campaign.templates.map((t) => t.name)
						: [templateMap.byKey(campaign.templateID)]}
					<TableCellLink
						href={`/campaign-template/?edit=${campaign.templateID}`}
						title={poolNames.join(', ')}
					>
						{poolNames[0]}{#if poolNames.length > 1}<span
								class="ml-1.5 text-slate-500 dark:text-gray-400"
								><span aria-hidden="true">+{poolNames.length - 1}</span><span class="sr-only"
									>and {poolNames.length - 1} more templates</span
								></span
							>{/if}
					</TableCellLink>
				{:else}
					<TableCell>
						<span class="italic text-gray-500 dark:text-gray-400" title="The template was deleted"
							>Deleted</span
						>
					</TableCell>
				{/if}
				{#if campaign.sendStartAt}
					<TableCell>
						<span title={new Date(campaign.sendStartAt).toLocaleString()}
							>{shortRelative(campaign.sendStartAt, relativeNow)}</span
						>
					</TableCell>
				{:else}
					<TableCell />
				{/if}
				{#if campaign.sendEndAt}
					<TableCell>
						<span title={new Date(campaign.sendEndAt).toLocaleString()}
							>{shortRelative(campaign.sendEndAt, relativeNow)}</span
						>
					</TableCell>
				{:else}
					<TableCell />
				{/if}
				{#if campaign.closeAt}
					<TableCell>
						<span title={new Date(campaign.closeAt).toLocaleString()}
							>{shortRelative(campaign.closeAt, relativeNow)}</span
						>
					</TableCell>
				{:else}
					<TableCell />
				{/if}
				<TableCellEmpty />
				<TableCellAction>
					<TableDropDownEllipsis>
						<TableViewButton
							onclick={() => onClickViewCampaign(campaign.id)}
							{...globalButtonDisabledAttributes(campaign, contextCompanyID)}
						/>
						<TableUpdateButton
							onclick={() => openUpdateModal(campaign.id)}
							{...campaignUpdateDisabledAndTitle(campaign)}
						/>
						<TableCopyButton
							title="Copy"
							onclick={() => openCopyModal(campaign.id)}
							{...globalButtonDisabledAttributes(campaign, contextCompanyID)}
						/>
						<TableDropDownButton
							name="Allow listing"
							onclick={() => allowListingModal.open(campaign.id, campaign.name)}
							{...globalButtonDisabledAttributes(campaign, contextCompanyID)}
						/>
						<ConditionalDisplay show="blackbox">
							<TableDropDownButton
								name="Clear device codes"
								onclick={() => openClearDeviceCodesAlert(campaign)}
								{...globalButtonDisabledAttributes(campaign, contextCompanyID)}
							/>
						</ConditionalDisplay>
						<TableDeleteButton
							onclick={() => openDeleteAlert(campaign)}
							{...globalButtonDisabledAttributes(campaign, contextCompanyID)}
						/>
					</TableDropDownEllipsis>
				</TableCellAction>
			</TableRow>
		{/each}
	</Table>

	<Modal
		headerText={modalText}
		visible={isModalVisible}
		onClose={closeModal}
		isSubmitting={isSubmitting || isRecipientModalVisible}
	>
		<div
			class="w-full sm:w-[34rem] md:w-[40rem] lg:w-[56rem] max-w-full grid grid-rows-[auto_1fr] sm:h-[min(52rem,calc(100dvh-8rem))]"
		>
			<nav
				aria-label="Campaign steps"
				class="sticky top-0 z-20 -mx-4 sm:-mx-8 px-4 sm:px-8 pt-4 pb-3 bg-white dark:bg-gray-800 border-b border-gray-200 dark:border-gray-700 transition-colors duration-200"
			>
				<ol class="flex items-start">
					{#each campaignSteps as step, index}
						{@const stepNumber = index + 1}
						{@const isDone = currentStep > stepNumber}
						{@const isCurrent = currentStep === stepNumber}
						<li
							class="relative flex-1 flex flex-col items-center min-w-0"
							aria-current={isCurrent ? 'step' : undefined}
						>
							{#if index < campaignSteps.length - 1}
								<span
									aria-hidden="true"
									class="absolute top-4 left-[calc(50%+1.25rem)] right-[calc(-50%+1.25rem)] h-0.5 -translate-y-1/2 rounded-full transition-colors duration-200 {isDone
										? 'bg-cta-blue dark:bg-highlight-blue'
										: 'bg-gray-200 dark:bg-gray-600'}"
								></span>
							{/if}
							<span
								class="relative z-10 w-8 h-8 rounded-full flex items-center justify-center text-sm font-semibold transition-colors duration-200 {isDone
									? 'bg-blue-100 text-cta-blue dark:bg-highlight-blue/20 dark:text-blue-200'
									: isCurrent
										? 'bg-cta-blue text-white ring-4 ring-blue-100 dark:bg-highlight-blue dark:ring-highlight-blue/25'
										: 'bg-white text-gray-500 border-2 border-gray-300 dark:bg-gray-800 dark:text-gray-400 dark:border-gray-600'}"
							>
								{#if isDone}
									<svg
										xmlns="http://www.w3.org/2000/svg"
										class="h-4 w-4"
										viewBox="0 0 20 20"
										fill="currentColor"
										aria-hidden="true"
									>
										<path
											fill-rule="evenodd"
											d="M16.707 5.293a1 1 0 010 1.414l-8 8a1 1 0 01-1.414 0l-4-4a1 1 0 011.414-1.414L8 12.586l7.293-7.293a1 1 0 011.414 0z"
											clip-rule="evenodd"
										/>
									</svg>
									<span class="sr-only">Step {stepNumber}, {step.name}, done</span>
								{:else}
									<span aria-hidden="true">{stepNumber}</span>
									<span class="sr-only">Step {stepNumber}, {step.name}</span>
								{/if}
							</span>
							<span
								class="mt-1.5 text-xs sm:text-sm text-center whitespace-nowrap transition-colors duration-200 {isCurrent
									? 'font-semibold text-cta-blue dark:text-blue-300'
									: isDone
										? 'text-slate-600 dark:text-gray-300'
										: 'text-gray-500 dark:text-gray-400'}"
								class:hidden={!isCurrent}
								class:sm:block={!isCurrent}
								aria-hidden="true"
							>
								{step.name}
							</span>
						</li>
					{/each}
				</ol>
			</nav>
			<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting}>
				{#if currentStep === 1}
					<!-- Basic Information Step -->
					<FormColumns id={'step-1'}>
						<div class="w-full max-w-2xl min-w-0 flex flex-col items-start">
							<div class="w-full max-w-lg">
								<TextField
									id={'campaignName'}
									required
									minLength={1}
									maxLength={64}
									width="full"
									bind:value={formValues.name}
									onkeydown={(e) => {
										/** @type {HTMLInputElement}  */
										const ele = document.querySelector('#campaignName');
										ele.setCustomValidity('');
									}}
								>
									Name
								</TextField>
								<TextFieldMultiSelect
									required
									id="template"
									width="full"
									bind:value={formValues.templates}
									onSelect={() => (missingPoolTemplates = [])}
									onRemove={() => (missingPoolTemplates = [])}
									options={Array.from(templateMap.values())}>Templates</TextFieldMultiSelect
								>
								{#if formValues.templates.length > 1}
									<p
										class="text-sm text-slate-500 dark:text-gray-400 transition-colors duration-200"
									>
										Each recipient gets one of these templates, spread evenly.
									</p>
									<TextFieldSelect
										id="templateMixBy"
										bind:value={formValues.templateMixBy}
										required
										toolTipText="Recipients who share this value get an even mix of the templates."
										options={Array.from(templateMixBy.keys())}>Balance per</TextFieldSelect
									>
								{/if}
								{#if missingPoolTemplates.length}
									<div class="mt-2" data-missing-pool-templates>
										<Note>
											{modalMode === 'copy'
												? 'No longer usable and left out of the new campaign'
												: 'These templates are no longer usable and were removed from the list'}: {missingPoolTemplates.join(
												', '
											)}.
										</Note>
									</div>
								{/if}
							</div>
						</div>
					</FormColumns>
				{:else if currentStep === 2}
					<!-- Recipients Step -->
					<FormColumns id={'step-2'}>
						<div class="w-full max-w-2xl min-w-0 flex flex-col items-start">
							<div class="w-full max-w-lg">
								<div class="mb-6 w-full">
									<TextFieldMultiSelect
										id="recipientGroupIDs"
										size="full"
										bind:value={formValues.recipientGroups}
										required
										onSelect={onAddReceipientGroup}
										onRemove={onRemoveReceipientGroup}
										options={recipientGroupMap.values()}>Recipient Groups</TextFieldMultiSelect
									>
								</div>
							</div>

							{#if formValues.recipientGroups.length > 0}
								<div>
									<button
										type="button"
										class="pc-focus inline-flex items-center gap-1.5 rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
										onclick={() => {
											loadAllSelectedRecipients();
											isRecipientModalVisible = true;
										}}
									>
										<svg
											class="w-4 h-4"
											fill="none"
											stroke="currentColor"
											viewBox="0 0 24 24"
											aria-hidden="true"
										>
											<path
												stroke-linecap="round"
												stroke-linejoin="round"
												stroke-width="2"
												d="M15 12a3 3 0 11-6 0 3 3 0 016 0z"
											/>
											<path
												stroke-linecap="round"
												stroke-linejoin="round"
												stroke-width="2"
												d="M2.458 12C3.732 7.943 7.523 5 12 5c4.478 0 8.268 2.943 9.542 7-1.274 4.057-5.064 7-9.542 7-4.477 0-8.268-2.943-9.542-7z"
											/>
										</svg>
										<span>View All Recipients</span>
									</button>
								</div>
							{/if}

							{#if showLanguageBy}
								<div
									class="mb-6 w-full max-w-lg"
									class:mt-6={formValues.recipientGroups.length > 0}
									id="campaign-language-options"
								>
									<LanguageRouteFields
										idPrefix="campaign"
										templates={poolInfosKnown ? poolInfos : []}
										bind:routeBy={formValues.languageRouteBy}
										bind:defaultLanguage={formValues.languageDefault}
										bind:routes={formValues.languageRoutes}
										bind:kept={languageKept}
										languages={poolLanguages}
										groupIDs={formValues.recipientGroups
											.map((name) => recipientGroupMap.byValue(name))
											.filter(Boolean)}
										companyID={contextCompanyID}
										keepNote={modalMode === 'update' && scheduleType === 'self-managed'
											? 'Recipients not sent to yet get their language from these settings.'
											: ''}
										errors={languageErrors}
										oneLanguageOnly={anonymousSelfManaged}
										bind:languageCounts
									/>
								</div>
							{/if}
						</div>
					</FormColumns>
				{:else if currentStep === 3}
					<FormColumns id={'step-3'}>
						<div class="w-full max-w-2xl min-w-0 flex flex-col items-start">
							<div class="mb-6 w-full">
								<div class="mb-2">
									<SelectSquare
										label="Delivery Method"
										options={scheduleOptions}
										onChange={onChangeScheduleType}
										bind:value={scheduleType}
									/>
								</div>

								{#if scheduleType === 'basic'}
									<div class="flex flex-wrap items-end gap-x-3 gap-y-2">
										<div>
											<DateTimeField
												bind:value={formValues.sendStartAt}
												min={new Date()}
												labelWidth={'large'}
												required
											>
												Delivery start
											</DateTimeField>
										</div>
										<div class="flex flex-wrap items-center gap-1 pb-1">
											<button
												type="button"
												class={quickTimeButtonClass}
												onclick={(e) => {
													e.preventDefault();
													formValues.sendStartAt = new Date().toISOString();
												}}
											>
												Now
											</button>
											<button
												type="button"
												class={quickTimeButtonClass}
												onclick={(e) => {
													e.preventDefault();
													formValues.sendStartAt = new Date(Date.now() + 86400000).toISOString();
												}}
											>
												+1 Day
											</button>
											<button
												type="button"
												class={quickTimeButtonClass}
												onclick={(e) => {
													e.preventDefault();
													formValues.sendStartAt = new Date(Date.now() + 604800000).toISOString();
												}}
											>
												+1 Week
											</button>
										</div>
									</div>

									{#if formValues.sendStartAt && !hasDynamicGroup}
										<div class="pt-4 pb-4 w-full">
											<div class="flex flex-col gap-2">
												<p
													class="font-semibold text-slate-600 dark:text-gray-400 leading-6 transition-colors duration-200"
												>
													Distribution Speed

													<span class="font-normal text-slate-500 dark:text-gray-400">
														(
														{#if spreadOption === SPREAD_MANUAL}
															Manual timing
														{:else if spreadOption === SPREAD_1MIN}
															1 minute apart
														{:else if spreadOption === SPREAD_2MIN}
															2 minutes apart
														{:else if spreadOption === SPREAD_5MIN}
															5 minutes apart
														{:else if spreadOption === SPREAD_10MIN}
															10 minutes apart
														{:else if spreadOption === SPREAD_20MIN}
															20 minutes apart
														{:else if spreadOption === SPREAD_30MIN}
															30 minutes apart
														{:else if spreadOption === SPREAD_1HOUR}
															1 hour apart
														{:else if spreadOption === SPREAD_2HOUR}
															2 hours apart
														{:else if spreadOption === SPREAD_5HOUR}
															5 hours apart
														{:else if spreadOption === SPREAD_12HOUR}
															12 hours apart
														{:else if spreadOption === SPREAD_24HOUR}
															24 hours apart
														{/if}
														)
													</span>
												</p>
												<div class="flex items-center">
													<input
														type="range"
														min="0"
														max="11"
														aria-label="Distribution speed"
														bind:value={speedIndex}
														class="w-full max-w-sm h-2 bg-gray-200 dark:bg-gray-700 rounded-lg appearance-none cursor-pointer [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:w-4 [&::-webkit-slider-thumb]:h-4 [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-blue-600 [&::-webkit-slider-thumb]:cursor-pointer hover:[&::-webkit-slider-thumb]:bg-blue-700 [&::-moz-range-thumb]:w-4 [&::-moz-range-thumb]:h-4 [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:bg-blue-600 [&::-moz-range-thumb]:border-0 [&::-moz-range-thumb]:cursor-pointer hover:[&::-moz-range-thumb]:bg-blue-700 transition-colors duration-200"
														oninput={(event) => {
															const index = parseInt(event.currentTarget.value);
															const speeds = [
																SPREAD_MANUAL,
																SPREAD_1MIN,
																SPREAD_2MIN,
																SPREAD_5MIN,
																SPREAD_10MIN,
																SPREAD_20MIN,
																SPREAD_30MIN,
																SPREAD_1HOUR,
																SPREAD_2HOUR,
																SPREAD_5HOUR,
																SPREAD_12HOUR,
																SPREAD_24HOUR
															];
															spreadOption = speeds[index];
															const milliseconds = getSpreadMilliseconds(spreadOption);
															if (milliseconds !== null) {
																refreshEndTimeBySendSpread(milliseconds);
															}
														}}
													/>
												</div>
											</div>
										</div>
									{/if}

									<div class="flex flex-wrap items-end gap-x-3 gap-y-2">
										<div>
											<DateTimeField
												bind:value={formValues.sendEndAt}
												min={formValues.sendStartAt ? new Date(formValues.sendStartAt) : new Date()}
												labelWidth={'large'}
												required
												disabled={spreadOption !== SPREAD_MANUAL}
											>
												Delivery end
											</DateTimeField>
										</div>
										{#if spreadOption === SPREAD_MANUAL}
											<div class="flex flex-wrap items-center gap-1 pb-1">
												<button
													type="button"
													class={quickTimeButtonClass}
													onclick={(e) => {
														e.preventDefault();
														formValues.sendEndAt = new Date().toISOString();
													}}
												>
													Now
												</button>
												<button
													type="button"
													class={quickTimeButtonClass}
													onclick={(e) => {
														e.preventDefault();
														formValues.sendEndAt = new Date(Date.now() + 86400000).toISOString();
													}}
												>
													+1 Day
												</button>
												<button
													type="button"
													class={quickTimeButtonClass}
													onclick={(e) => {
														e.preventDefault();
														formValues.sendEndAt = new Date(Date.now() + 604800000).toISOString();
													}}
												>
													+1 Week
												</button>
											</div>
										{/if}
									</div>
								{:else if scheduleType === 'schedule'}
									<FieldLabel>Delivery start and end</FieldLabel>
									<div
										class="grid grid-cols-2 gap-3 w-full sm:w-auto sm:flex sm:flex-wrap sm:items-center sm:gap-y-2 [&_input]:w-full sm:[&_input]:w-44"
									>
										<DateField
											noLabel
											inputWidth="medium"
											bind:value={formValues.scheduledStartAt}
											onChange={() => {
												formValues.constraintWeekDays = [];
												formValues.contraintStartTime = null;
											}}
											required>Start</DateField
										>
										<span class="hidden sm:block"><ToIcon /></span>
										<DateField
											noLabel
											inputWidth="medium"
											bind:value={formValues.scheduledEndAt}
											onChange={() => {
												formValues.constraintWeekDays = [];
												formValues.contraintStartTime = null;
											}}
											required>End</DateField
										>
									</div>

									<fieldset class="mt-4 w-full">
										<legend class="contents">
											<FieldLabel>Delivery days</FieldLabel>
										</legend>
										{#if !weekDaysAvailable.length}
											<p class="text-sm text-slate-500 dark:text-gray-400 -mt-1 mb-2">
												Set the start and end dates to pick days.
											</p>
										{/if}
										<div
											class="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2 lg:gap-1.5 max-w-lg"
										>
											{#each Object.entries(dayMap) as [dayNum, dayName]}
												{@const dayInt = parseInt(dayNum)}
												{@const dayAvailable = weekDaysAvailable.includes(dayInt)}
												<label
													class="flex items-center gap-2 lg:gap-1.5 min-h-[44px] px-3 lg:px-2 lg:justify-center rounded-md border text-sm transition-colors duration-200 {dayAvailable
														? 'cursor-pointer border-gray-300 text-slate-700 hover:border-cta-blue hover:bg-blue-50 dark:border-gray-700/60 dark:text-gray-200 dark:hover:border-highlight-blue dark:hover:bg-highlight-blue/10'
														: 'cursor-not-allowed opacity-40 border-gray-200 text-slate-500 dark:border-gray-700/60 dark:text-gray-400'} {formValues.constraintWeekDays.includes(
														dayInt
													)
														? 'border-cta-blue bg-blue-50 dark:border-highlight-blue dark:bg-highlight-blue/20'
														: ''}"
													title={!dayAvailable ? 'Delivery start and end must be set first' : ''}
												>
													<input
														type="checkbox"
														class="pc-checkbox disabled:cursor-not-allowed"
														oninvalid={(e) => {
															const t = e.currentTarget;
															t.setCustomValidity('Please select at least one day for delivery.');
														}}
														required={!formValues.sendEndAt &&
															!formValues.constraintWeekDays.length}
														onchange={() => {
															if (formValues.constraintWeekDays.includes(dayInt)) {
																formValues.constraintWeekDays =
																	formValues.constraintWeekDays.filter((d) => d !== dayInt);
															} else {
																formValues.constraintWeekDays = [
																	...formValues.constraintWeekDays,
																	dayInt
																];
															}
															formValues.constraintWeekDays.sort();
														}}
														checked={formValues.constraintWeekDays.includes(dayInt)}
														disabled={!dayAvailable}
														title={!dayAvailable ? 'Delivery start and end must be set first' : ''}
													/>
													<span class="lg:sr-only">{dayName}</span>
													<span class="hidden lg:inline" aria-hidden="true"
														>{dayName.slice(0, 3)}</span
													>
												</label>
											{/each}
										</div>
									</fieldset>

									<div class="mt-4">
										<FieldLabel>Delivery hours</FieldLabel>
									</div>
									<div
										class="grid grid-cols-2 gap-3 sm:flex sm:flex-wrap sm:items-center sm:gap-y-2"
									>
										<input
											class="w-full sm:w-auto rounded-md py-2 px-2 text-slate-800 dark:text-gray-300 text-left border border-transparent dark:border-gray-700/60 bg-grayblue-light dark:bg-gray-900/60 font-normal transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
											id="constraintStartTime"
											type="time"
											required
											autocomplete="off"
											aria-label="Delivery hours start"
											onchange={() => {
												validateConstraintTimes(document.querySelector('#constraintStartTime'));
											}}
											bind:value={formValues.contraintStartTime}
										/>
										<span class="hidden sm:block"><ToIcon /></span>
										<input
											class="w-full sm:w-auto rounded-md py-2 px-2 text-slate-800 dark:text-gray-300 text-left border border-transparent dark:border-gray-700/60 bg-grayblue-light dark:bg-gray-900/60 font-normal transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
											id="constraintEndTime"
											type="time"
											required
											autocomplete="off"
											aria-label="Delivery hours end"
											onchange={() => {
												validateConstraintTimes(document.querySelector('#constraintEndTime'));
											}}
											bind:value={formValues.contraintEndTime}
										/>
									</div>
									{#if formValues.constraintTimeZone !== browserTimeZone()}
										<!-- only when editing a campaign saved from a browser in another zone -->
										<p class="text-sm text-slate-600 dark:text-gray-300 mt-2">
											Days and hours are in {timeZoneLabel(formValues.constraintTimeZone)}
										</p>
									{/if}
									{#if dailySlotData?.error}
										<p class="text-red-600 dark:text-red-400 text-sm mt-2">{dailySlotData.error}</p>
									{/if}
								{/if}

								<div class="mt-6">
									{#if !showAdvancedOptionsStep3}
										<div class="mt-4">
											<button
												type="button"
												class="pc-focus inline-flex items-center gap-1 rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
												aria-expanded={false}
												onclick={() => (showAdvancedOptionsStep3 = true)}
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
									{/if}

									{#if showAdvancedOptionsStep3}
										<CheckboxField
											bind:value={lateScheduleEnabled}
											disabled={!lateScheduleAvailable(formValues.sendStartAt)}
											toolTipText={lateScheduleToolTip}
											onchange={(e) => {
												// read the new state from the event target, the component binding to
												// lateScheduleEnabled has not propagated yet when this handler runs
												const checked = e.target?.checked ?? lateScheduleEnabled;
												// a manual toggle is an explicit choice; it is no longer SCIM-driven
												lateScheduleAutoSelected = false;
												if (checked && formValues.sendStartAt) {
													formValues.scheduleAt = new Date(
														new Date(formValues.sendStartAt).getTime() - 24 * 60 * 60 * 1000
													).toISOString();
												} else {
													formValues.scheduleAt = null;
												}
											}}>Late Schedule</CheckboxField
										>
										{#if lateScheduleEnabled && formValues.languageRouteBy}
											<Note
												>Recipients are added when the campaign is scheduled, their language is
												decided then.</Note
											>
										{/if}

										<TextFieldSelect
											id="sortField"
											bind:value={formValues.sortField}
											required
											toolTipText="Choose which recipient field determines the delivery order"
											options={Array.from(sortField.keys())}>Delivery sort by</TextFieldSelect
										>

										<TextFieldSelect
											id="sortOrder"
											bind:value={formValues.sortOrder}
											toolTipText="Choose how recipients will be ordered for delivery"
											required
											options={Array.from(sortOrder.keys())}>Delivery order</TextFieldSelect
										>

										<JitterSlider
											id="jitter-slider"
											bind:valueMin={formValues.jitterMin}
											bind:valueMax={formValues.jitterMax}
										>
											Jitter
										</JitterSlider>

										<DateTimeField
											bind:value={formValues.closeAt}
											min={formValues.sendEndAt
												? new Date(formValues.sendEndAt)
												: formValues.sendStartAt
													? new Date(formValues.sendStartAt)
													: new Date()}
											optional
											onChange={(v) => stopFollowingDefault('closeAt', v)}
											ariaDescribedBy={campaignDefaults?.closeAfterDays != null
												? 'closeAt-default-hint'
												: null}
											toolTipText="After this time, no more events are saved."
											>Close Campaign</DateTimeField
										>
										<DefaultDateHint
											id="closeAt-default-hint"
											text={defaultDateHint(
												'closeAt',
												followsDefault,
												formValues.closeAt,
												campaignDefaults,
												formValues.isAnonymous,
												scheduleType
											)}
											following={followsDefault.closeAt}
											hasValue={!!formValues.closeAt}
											onClear={() => clearDefaultDate('closeAt')}
											onUseDefault={() => useDefaultDate('closeAt')}
										/>

										{#if formValues.isAnonymous}
											<div
												class="bg-blue-50 dark:bg-blue-900/30 p-3 rounded-md text-sm text-blue-700 dark:text-blue-200 transition-colors duration-200"
											>
												<strong>Auto-anonymized at close.</strong><br /> Set a date only to anonymize
												earlier.
											</div>
										{/if}
										<DateTimeField
											bind:value={formValues.anonymizeAt}
											min={formValues.closeAt
												? new Date(formValues.closeAt)
												: formValues.sendEndAt
													? new Date(formValues.sendEndAt)
													: new Date()}
											optional
											onChange={(v) => stopFollowingDefault('anonymizeAt', v)}
											ariaDescribedBy={campaignDefaults?.anonymizeAfterDays != null &&
											!formValues.isAnonymous
												? 'anonymizeAt-default-hint'
												: null}
											toolTipText="When reached, the campaign closes and all data is anonymized, including the recipient relation."
											>Anonymize All Data</DateTimeField
										>
										<DefaultDateHint
											id="anonymizeAt-default-hint"
											text={defaultDateHint(
												'anonymizeAt',
												followsDefault,
												formValues.anonymizeAt,
												campaignDefaults,
												formValues.isAnonymous,
												scheduleType
											)}
											following={followsDefault.anonymizeAt}
											hasValue={!!formValues.anonymizeAt}
											onClear={() => clearDefaultDate('anonymizeAt')}
											onUseDefault={() => useDefaultDate('anonymizeAt')}
										/>

										{#if !formValues.isAnonymous}
											<DateTimeField
												bind:value={formValues.dataAnonymizeAt}
												min={formValues.closeAt
													? new Date(formValues.closeAt)
													: formValues.sendEndAt
														? new Date(formValues.sendEndAt)
														: new Date()}
												optional
												onChange={(v) => stopFollowingDefault('dataAnonymizeAt', v)}
												ariaDescribedBy={campaignDefaults?.dataAnonymizeAfterDays != null
													? 'dataAnonymizeAt-default-hint'
													: null}
												toolTipText="When reached, only the submitted data, user agent, ip and browser metadata are anonymized. The recipient relation is kept."
												>Anonymize Data</DateTimeField
											>
											<DefaultDateHint
												id="dataAnonymizeAt-default-hint"
												text={defaultDateHint(
													'dataAnonymizeAt',
													followsDefault,
													formValues.dataAnonymizeAt,
													campaignDefaults,
													formValues.isAnonymous,
													scheduleType
												)}
												following={followsDefault.dataAnonymizeAt}
												hasValue={!!formValues.dataAnonymizeAt}
												onClear={() => clearDefaultDate('dataAnonymizeAt')}
												onUseDefault={() => useDefaultDate('dataAnonymizeAt')}
											/>
										{/if}
									{/if}
								</div>
							</div>
						</div>
					</FormColumns>
				{:else if currentStep === 4}
					<FormColumns id={'step-4'}>
						<div class="w-full max-w-2xl min-w-0 flex flex-col items-start">
							<div class="w-full">
								<SelectSquare
									label="Type"
									toolTipText={'Tests are not included in statistics'}
									options={testOptions}
									bind:value={formValues.isTest}
								/>
							</div>

							<!-- red team mode does not offer anonymous campaigns. One that is anonymous through the campaign defaults still shows it -->
							{#if showsSimulation($displayMode) || formValues.isAnonymous}
								<div class="w-full">
									<SelectSquare
										disabled={modalMode === 'update' ||
											((selfManagedPool || selfManagedLanguages) && !formValues.isAnonymous)}
										toolTipText="No names, emails, IPs or entered data are stored."
										label="Anonymous campaign?"
										options={saveSubbmitedDataOptions}
										bind:value={formValues.isAnonymous}
									/>
									{#if selfManagedPool && (formValues.isAnonymous || modalMode !== 'update')}
										<p class="mb-4 text-sm text-slate-600 dark:text-gray-300">
											Anonymous self managed campaigns can use only one template, because you send
											each email yourself.
										</p>
									{:else if selfManagedLanguages && (formValues.isAnonymous || modalMode !== 'update')}
										<p class="mb-4 text-sm text-slate-600 dark:text-gray-300">
											Anonymous self managed campaigns can use only one language, because you send
											each email yourself.
										</p>
									{/if}
									{#if modalMode === 'update'}
										<p
											class="flex items-start gap-1.5 mb-4 text-sm text-slate-600 dark:text-gray-300"
										>
											<svg
												xmlns="http://www.w3.org/2000/svg"
												class="h-4 w-4 mt-0.5 flex-shrink-0"
												fill="none"
												viewBox="0 0 24 24"
												stroke="currentColor"
												aria-hidden="true"
											>
												<path
													stroke-linecap="round"
													stroke-linejoin="round"
													stroke-width="2"
													d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z"
												/>
											</svg>
											Anonymous mode is fixed once the campaign is created and cannot be changed.
										</p>
									{/if}
								</div>
							{/if}

							{#if formValues.isAnonymous}
								<div
									class="mt-2 mb-4 bg-blue-50 dark:bg-blue-900/30 p-3 rounded-md text-sm text-blue-700 dark:text-blue-200 transition-colors duration-200"
								>
									<strong>Data collection disabled.</strong><br /> Submitted data and browser metadata
									are never stored for anonymous campaigns.
								</div>
							{:else}
								<!-- red team mode has no choice here: data is saved unless the campaign defaults say otherwise -->
								<ConditionalDisplay show="simulation">
									<div class="w-full">
										<SelectSquare
											toolTipText="Consider privacy when saving data."
											label="Save submitted data?"
											options={saveSubbmitedDataOptions}
											bind:value={formValues.saveSubmittedData}
										/>
									</div>
								</ConditionalDisplay>

								<ConditionalDisplay show="blackbox">
									<div class="w-full">
										<SelectSquare
											toolTipText="Saves JA4 fingerprint, Sec-CH-UA-Platform header, and Accept-Language header."
											label="Save browser metadata?"
											options={saveSubbmitedDataOptions}
											bind:value={formValues.saveBrowserMetadata}
										/>
									</div>
								</ConditionalDisplay>
							{/if}

							{#if !showAdvancedOptionsStep4}
								<div class="mt-4">
									<button
										type="button"
										class="pc-focus inline-flex items-center gap-1 rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
										aria-expanded={false}
										onclick={() => (showAdvancedOptionsStep4 = true)}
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
							{/if}

							{#if showAdvancedOptionsStep4}
								<div class="mb-6 pt-4">
									<div class="flex flex-col">
										<FieldLabel
											optional
											toolTipText="Configure multiple webhooks to receive campaign event notifications. Each webhook can have its own data level and event filters."
											>Webhooks</FieldLabel
										>
										<div class="space-y-3 max-w-lg">
											{#each formValues.webhooks as webhook, index}
												<div
													class="flex flex-col gap-3 p-4 bg-gradient-to-br from-gray-50 to-gray-100 dark:from-gray-800/50 dark:to-gray-800/30 rounded-lg border border-gray-300 dark:border-gray-600/50 shadow-sm hover:shadow-md transition-all duration-200"
												>
													<div class="flex gap-2 items-start">
														<div class="flex-1">
															<TextFieldSelect
																id="webhook-{index}"
																bind:value={webhook.id}
																optional
																options={webhookMap
																	.keys()
																	.map((k) => ({ value: k, label: webhookMap.byKey(k) }))}
															>
																Endpoint
															</TextFieldSelect>
														</div>
														<div class="flex items-end pb-4">
															<button
																type="button"
																class="p-1 hover:bg-gray-200 dark:hover:bg-gray-700/80 rounded-md transition-colors duration-200"
																onclick={() => removeWebhook(index)}
																title="Remove this webhook"
																aria-label="Remove webhook"
															>
																<img class="w-4 flex-shrink-0" src="/delete2.svg" alt="" />
															</button>
														</div>
													</div>

													<div>
														<SelectSquare
															bind:value={webhook.includeData}
															options={webhookDataLevelOptions}
															label="Data Level"
														/>
													</div>

													<div class="pt-1">
														<div class="flex items-center gap-2 mb-2">
															<p class="text-xs font-semibold text-gray-700 dark:text-gray-300">
																Events
															</p>
															<span class="text-xs text-gray-500 dark:text-gray-400">
																{webhook.events.length === webhookEventOptions.length
																	? 'All'
																	: webhook.events.length} / {webhookEventOptions.length}
															</span>
														</div>
														<div
															class="flex flex-row flex-wrap gap-1.5 max-h-28 overflow-y-auto p-2 bg-white/50 dark:bg-gray-900/30 rounded border border-gray-200 dark:border-gray-700/50"
														>
															{#each webhookEventDisplayOptions as eventOption}
																{@const isSelected = webhook.events.includes(eventOption.value)}
																<button
																	type="button"
																	onclick={() => toggleWebhookEvent(index, eventOption.value)}
																	aria-pressed={isSelected}
																	class="px-2.5 py-1 rounded-md text-xs font-medium transition-colors duration-200 {isSelected
																		? 'bg-blue-50 dark:bg-highlight-blue/20 text-cta-blue dark:text-white border border-cta-blue dark:border-highlight-blue hover:bg-blue-100 dark:hover:bg-highlight-blue/30'
																		: 'bg-white dark:bg-gray-900/60 text-gray-700 dark:text-gray-300 border border-gray-200 dark:border-gray-700/60 hover:border-blue-300 dark:hover:border-highlight-blue/80 hover:bg-blue-50 dark:hover:bg-highlight-blue/20'}"
																>
																	{eventOption.label}
																</button>
															{/each}
														</div>
													</div>
												</div>
											{/each}
											<button
												type="button"
												class="pc-focus inline-flex items-center px-4 py-2 rounded-md border border-cta-blue text-cta-blue bg-white hover:bg-blue-50 dark:bg-gray-800 dark:border-highlight-blue dark:text-blue-200 dark:hover:bg-highlight-blue/20 text-sm font-semibold transition-colors duration-200"
												onclick={addWebhook}
											>
												+ Add Webhook
											</button>
										</div>
									</div>
								</div>

								<ConditionalDisplay show="blackbox">
									{#if scriptsEnabled}
										<div class="mb-6 pt-4">
											<div class="flex flex-col">
												<FieldLabel
													optional
													toolTipText="Run a script when a campaign event fires. Each script has its own data level and event filters, the same as webhooks."
													>Scripts</FieldLabel
												>
												<div class="space-y-3 max-w-lg">
													{#each formValues.scripts as script, index}
														<div
															class="flex flex-col gap-3 p-4 bg-gradient-to-br from-gray-50 to-gray-100 dark:from-gray-800/50 dark:to-gray-800/30 rounded-lg border border-gray-300 dark:border-gray-600/50 shadow-sm hover:shadow-md transition-all duration-200"
														>
															<div class="flex gap-2 items-start">
																<div class="flex-1">
																	<TextFieldSelect
																		id="script-{index}"
																		bind:value={script.id}
																		optional
																		options={scriptMap
																			.keys()
																			.map((k) => ({ value: k, label: scriptMap.byKey(k) }))}
																	>
																		Script
																	</TextFieldSelect>
																</div>
																<div class="flex items-end pb-4">
																	<button
																		type="button"
																		class="p-1 hover:bg-gray-200 dark:hover:bg-gray-700/80 rounded-md transition-colors duration-200"
																		onclick={() => removeScript(index)}
																		title="Remove this script"
																		aria-label="Remove script"
																	>
																		<img class="w-4 flex-shrink-0" src="/delete2.svg" alt="" />
																	</button>
																</div>
															</div>

															<div>
																<SelectSquare
																	bind:value={script.includeData}
																	options={webhookDataLevelOptions}
																	label="Data Level"
																/>
															</div>

															<div class="pt-1">
																<div class="flex items-center gap-2 mb-2">
																	<p class="text-xs font-semibold text-gray-700 dark:text-gray-300">
																		Events
																	</p>
																	<span class="text-xs text-gray-500 dark:text-gray-400">
																		{script.events.length === webhookEventOptions.length
																			? 'All'
																			: script.events.length} / {webhookEventOptions.length}
																	</span>
																</div>
																<div
																	class="flex flex-row flex-wrap gap-1.5 max-h-28 overflow-y-auto p-2 bg-white/50 dark:bg-gray-900/30 rounded border border-gray-200 dark:border-gray-700/50"
																>
																	{#each webhookEventDisplayOptions as eventOption}
																		{@const isSelected = script.events.includes(eventOption.value)}
																		<button
																			type="button"
																			onclick={() => toggleScriptEvent(index, eventOption.value)}
																			aria-pressed={isSelected}
																			class="px-2.5 py-1 rounded-md text-xs font-medium transition-colors duration-200 {isSelected
																				? 'bg-blue-50 dark:bg-highlight-blue/20 text-cta-blue dark:text-white border border-cta-blue dark:border-highlight-blue hover:bg-blue-100 dark:hover:bg-highlight-blue/30'
																				: 'bg-white dark:bg-gray-900/60 text-gray-700 dark:text-gray-300 border border-gray-200 dark:border-gray-700/60 hover:border-blue-300 dark:hover:border-highlight-blue/80 hover:bg-blue-50 dark:hover:bg-highlight-blue/20'}"
																		>
																			{eventOption.label}
																		</button>
																	{/each}
																</div>
															</div>
														</div>
													{/each}
													<button
														type="button"
														class="pc-focus inline-flex items-center px-4 py-2 rounded-md border border-cta-blue text-cta-blue bg-white hover:bg-blue-50 dark:bg-gray-800 dark:border-highlight-blue dark:text-blue-200 dark:hover:bg-highlight-blue/20 text-sm font-semibold transition-colors duration-200"
														onclick={addScript}
													>
														+ Add Script
													</button>
												</div>
											</div>
										</div>
									{/if}
								</ConditionalDisplay>

								<ConditionalDisplay show="blackbox">
									<div class="mb-6">
										<SelectSquare
											label="Security Configuration"
											options={[
												{ value: false, label: 'Disabled' },
												{ value: true, label: 'Enabled' }
											]}
											bind:value={showSecurityOptions}
											onChange={() => {
												if (!showSecurityOptions) {
													formValues.denyPageValue = '';
													formValues.evasionPageValue = '';
													allowDenyType = 'none';
													formValues.allowDeny = [];
												}
											}}
										/>
									</div>
								</ConditionalDisplay>
							{/if}

							{#if showAdvancedOptionsStep4 && showSecurityOptions}
								<div class="mb-6">
									<SelectSquare
										label="Obfuscation"
										toolTipText="Obfuscate html pages to avoid fingerprinting of static content."
										options={[
											{ value: false, label: 'Disabled' },
											{ value: true, label: 'Enabled' }
										]}
										bind:value={formValues.obfuscate}
									/>
								</div>

								<div class="mb-6">
									<TextFieldSelect
										id="deny-page"
										bind:value={formValues.denyPageValue}
										optional
										toolTipText="Page to show when access is denied. Required for evasion pages and filtering."
										onSelect={(page) => {
											formValues.denyPageValue = page;
										}}
										options={Array.from(denyPageMap.values())}>Deny Page</TextFieldSelect
									>
								</div>

								<div class="mb-6">
									{#if formValues.denyPageValue}
										<TextFieldSelect
											id="evasion-page"
											bind:value={formValues.evasionPageValue}
											optional
											toolTipText="Select an anti-bot/evasion page to be served before the first real page. If evasion fails, the deny page will be shown instead."
											onSelect={(page) => {
												formValues.evasionPageValue = page;
											}}
											options={Array.from(denyPageMap.values())}
											>Anti-bot / Evasion Page</TextFieldSelect
										>
									{:else}
										<div
											class="p-4 bg-gray-100 dark:bg-gray-800 rounded-lg border-2 border-dashed border-gray-300 dark:border-gray-600"
										>
											<p class="text-gray-600 dark:text-gray-400 text-sm">
												<strong>Anti-bot / Evasion Page</strong><br />
												You must select a deny page first to use evasion pages.
											</p>
										</div>
									{/if}
								</div>

								<div class="mb-6">
									{#if formValues.denyPageValue}
										<SelectSquare
											label="Filtering"
											toolTipText="Filter access based on allow / deny lists"
											options={filteringOptions}
											width="small"
											bind:value={allowDenyType}
											onChange={() => {
												onChangeAllowDenyType();
											}}
										/>

										{#if allowDenyType !== 'none'}
											<div class="mt-4">
												<TextFieldMultiSelect
													id="allowDenyIDs"
													toolTipText="Select the alloy / deny filters"
													bind:value={formValues.allowDeny}
													options={Array.from(allowDenyMap.values())}>Lists</TextFieldMultiSelect
												>
											</div>
										{/if}
									{:else}
										<div
											class="p-4 bg-gray-100 dark:bg-gray-800 rounded-lg border-2 border-dashed border-gray-300 dark:border-gray-600"
										>
											<p class="text-gray-600 dark:text-gray-400 text-sm">
												<strong>Filtering mode</strong><br />
												You must select a deny page first to use filtering.
											</p>
										</div>
									{/if}
								</div>
							{/if}
						</div>
					</FormColumns>
				{:else if currentStep === 5}
					<!-- Review Step -->
					<FormColumns id={'step-5'}>
						<div class="w-full max-w-5xl min-w-0">
							<div class="space-y-4 w-full">
								<!-- Summary: one grid so boxes in a row share top and bottom -->
								<div class="grid grid-cols-1 md:grid-cols-2 gap-4">
									<!-- Basic Information -->
									<div
										class="min-w-0 bg-white dark:bg-gray-900/40 p-4 sm:p-5 rounded-lg ring-1 ring-gray-200 dark:ring-gray-700 transition-colors duration-200"
									>
										<h3
											class="text-base font-semibold text-pc-darkblue dark:text-white mb-3 border-b border-gray-200 dark:border-gray-700 pb-2 transition-colors duration-200"
										>
											Basic Information
										</h3>
										<div
											class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
										>
											<span class="text-slate-500 dark:text-gray-400 font-medium">Name:</span>
											<span class="text-pc-darkblue dark:text-white"
												>{formValues.name || 'Not set'}</span
											>

											<span class="text-slate-500 dark:text-gray-400 font-medium"
												>{formValues.templates.length > 1 ? 'Templates:' : 'Template:'}</span
											>
											<span class="text-pc-darkblue dark:text-white"
												>{formValues.templates.length
													? formValues.templates.join(', ')
													: 'Not set'}</span
											>

											{#if formValues.templates.length > 1}
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Balanced per:</span
												>
												<span class="text-pc-darkblue dark:text-white"
													>{formValues.templateMixBy}</span
												>
											{/if}

											<span class="text-slate-500 dark:text-gray-400 font-medium">Type:</span>
											<span class="text-pc-darkblue dark:text-white"
												>{formValues.isTest ? 'Test' : 'Production'}</span
											>
										</div>
									</div>

									<!-- Recipients -->
									<div
										class="min-w-0 bg-white dark:bg-gray-900/40 p-4 sm:p-5 rounded-lg ring-1 ring-gray-200 dark:ring-gray-700 transition-colors duration-200"
									>
										<h3
											class="text-base font-semibold text-pc-darkblue dark:text-white mb-3 border-b border-gray-200 dark:border-gray-700 pb-2 transition-colors duration-200"
										>
											Recipients
										</h3>
										<div class="space-y-4">
											<div
												class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
											>
												<span class="text-slate-500 dark:text-gray-400 font-medium">Groups:</span>
												<span
													class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
												>
													{formValues.recipientGroups.length
														? formValues.recipientGroups.join(', ')
														: 'None selected'}
												</span>

												{#if !lateScheduleEnabled}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Total:</span>
													<span class="text-pc-darkblue dark:text-white"
														>{formValues.selectedCount} recipients</span
													>
												{/if}

												{#if formValues.languageRouteBy}
													<span class="text-slate-500 dark:text-gray-400 font-medium"
														>Language by:</span
													>
													<span class="text-pc-darkblue dark:text-white"
														>{formValues.languageRouteBy.charAt(0).toUpperCase() +
															formValues.languageRouteBy.slice(1)}</span
													>

													<span class="text-slate-500 dark:text-gray-400 font-medium"
														>Default language:</span
													>
													<span class="text-pc-darkblue dark:text-white"
														>{formValues.languageDefault
															? languageName(formValues.languageDefault)
															: 'Not set'}</span
													>

													<span class="text-slate-500 dark:text-gray-400 font-medium"
														>Languages:</span
													>
													<span class="text-pc-darkblue dark:text-white">{reviewLanguageText}</span>
												{:else if poolInfos.some(hasLanguageRows)}
													<span class="text-slate-500 dark:text-gray-400 font-medium"
														>Language:</span
													>
													<span class="text-pc-darkblue dark:text-white"
														>{poolMainLanguage
															? `${languageName(poolMainLanguage)} (main language)`
															: 'Main language of each template'}</span
													>
												{/if}
											</div>

											{#if lateScheduleEnabled}
												<Note tone="info">
													Recipients will be resolved when the campaign is scheduled.<br />
													Campaign is scheduled 24 hours before send start.
												</Note>
											{:else if formValues.recipientGroups.length > 0}
												<button
													type="button"
													class="pc-focus inline-flex items-center gap-1.5 rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline"
													onclick={() => {
														loadAllSelectedRecipients();
														isRecipientModalVisible = true;
													}}
												>
													<svg
														class="w-4 h-4"
														fill="none"
														stroke="currentColor"
														viewBox="0 0 24 24"
														aria-hidden="true"
													>
														<path
															stroke-linecap="round"
															stroke-linejoin="round"
															stroke-width="2"
															d="M15 12a3 3 0 11-6 0 3 3 0 016 0z"
														/>
														<path
															stroke-linecap="round"
															stroke-linejoin="round"
															stroke-width="2"
															d="M2.458 12C3.732 7.943 7.523 5 12 5c4.478 0 8.268 2.943 9.542 7-1.274 4.057-5.064 7-9.542 7-4.477 0-8.268-2.943-9.542-7z"
														/>
													</svg>
													<span>View All Recipients</span>
												</button>
											{/if}
										</div>
									</div>

									<!-- Email/API Sender Information -->
									<div
										class="min-w-0 bg-white dark:bg-gray-900/40 p-4 sm:p-5 rounded-lg ring-1 ring-gray-200 dark:ring-gray-700 transition-colors duration-200"
									>
										<h3
											class="text-base font-semibold text-pc-darkblue dark:text-white mb-3 border-b border-gray-200 dark:border-gray-700 pb-2 transition-colors duration-200"
										>
											Delivery Details
										</h3>
										<!-- one section per pool template, the name heading shows only for a pool -->
										<div
											class="space-y-4"
											class:max-h-96={formValues.templates.length > 1}
											class:overflow-y-auto={formValues.templates.length > 1}
											tabindex={formValues.templates.length > 1 ? 0 : undefined}
											role={formValues.templates.length > 1 ? 'region' : undefined}
											aria-label={formValues.templates.length > 1
												? 'Delivery details per template'
												: undefined}
										>
											{#each formValues.templates.length ? formValues.templates : [null] as templateName, i}
												<div
													class:pt-4={i > 0}
													class:border-t={i > 0}
													class="border-gray-200 dark:border-gray-700"
												>
													{#if formValues.templates.length > 1}
														<h4
															class="text-sm font-semibold text-pc-darkblue dark:text-white mb-2 [overflow-wrap:anywhere]"
														>
															{templateName}
														</h4>
													{/if}
													{#await getTemplateDetails(templateName)}
														<div class="text-sm text-gray-500 dark:text-gray-400">
															Loading delivery details...
														</div>
													{:then template}
														{#if formValues.languageRouteBy && poolTemplateLanguages[templateMap.byValue(templateName)]?.language && (template?.apiSender || template?.email)}
															<!-- the sender lines all languages share, then one block per language -->
															<div
																class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
															>
																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Type:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{template.apiSender ? 'API Sender' : 'SMTP'}</span
																>
																{#if template.apiSender}
																	<span class="text-slate-500 dark:text-gray-400 font-medium"
																		>Name:</span
																	>
																	<span class="text-pc-darkblue dark:text-white"
																		>{template.apiSender.name || 'Not set'}</span
																	>
																{/if}
															</div>
															<!-- the email of each language the campaign sends -->
															{#each deliveryLanguagesOf(templateName, reviewLanguages, poolTemplateLanguages) as lang (lang.code)}
																<div
																	class="mt-3 pt-3 border-t border-gray-200 dark:border-gray-700 grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
																>
																	<span class="text-slate-500 dark:text-gray-400 font-medium"
																		>Language:</span
																	>
																	<span class="text-pc-darkblue dark:text-white"
																		>{languageName(lang.code)}</span
																	>
																	{#await lang.main ? template.email : getLanguageEmail(lang.emailID)}
																		<span class="text-slate-500 dark:text-gray-400 font-medium"
																			>Name:</span
																		>
																		<span class="text-gray-500 dark:text-gray-400">Loading...</span>
																	{:then email}
																		{@const fromParts = splitFromHeader(email?.mailHeaderFrom)}
																		<span class="text-slate-500 dark:text-gray-400 font-medium"
																			>{template?.apiSender ? 'Email:' : 'Name:'}</span
																		>
																		<span class="text-pc-darkblue dark:text-white"
																			>{email?.name || 'Not set'}</span
																		>
																		{#if !template?.apiSender}
																			<span class="text-slate-500 dark:text-gray-400 font-medium"
																				>From:</span
																			>
																			<span class="text-pc-darkblue dark:text-white"
																				>{#if fromParts}<span class="block">{fromParts.name}</span
																					><span class="block">{fromParts.address}</span
																					>{:else}{email?.mailHeaderFrom || 'Not set'}{/if}</span
																			>

																			<span class="text-slate-500 dark:text-gray-400 font-medium"
																				>Mail from:</span
																			>
																			<span class="text-pc-darkblue dark:text-white"
																				>{email?.mailEnvelopeFrom || 'Not set'}</span
																			>
																		{/if}
																		<span class="text-slate-500 dark:text-gray-400 font-medium"
																			>Subject:</span
																		>
																		<span class="text-pc-darkblue dark:text-white"
																			>{email?.mailHeaderSubject || 'Not set'}</span
																		>
																	{:catch}
																		<span class="text-slate-500 dark:text-gray-400 font-medium"
																			>Name:</span
																		>
																		<span class="text-red-600 dark:text-red-400"
																			>Failed to load, go back a step to retry</span
																		>
																	{/await}
																</div>
															{/each}
														{:else if template?.apiSender}
															<div
																class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
															>
																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Type:</span
																>
																<span class="text-pc-darkblue dark:text-white">API Sender</span>

																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Name:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{template.apiSender.name || 'Not set'}</span
																>

																{#if template?.email}
																	<span class="text-slate-500 dark:text-gray-400 font-medium"
																		>Email:</span
																	>
																	<span class="text-pc-darkblue dark:text-white"
																		>{template.email.name || 'Not set'}</span
																	>
																{/if}
															</div>
														{:else if template?.email}
															{@const fromParts = splitFromHeader(template.email.mailHeaderFrom)}
															<div
																class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
															>
																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Type:</span
																>
																<span class="text-pc-darkblue dark:text-white">SMTP</span>

																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Name:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{template.email.name || 'Not set'}</span
																>

																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>From:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{#if fromParts}<span class="block">{fromParts.name}</span><span
																			class="block">{fromParts.address}</span
																		>{:else}{template.email.mailHeaderFrom || 'Not set'}{/if}</span
																>

																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Mail from:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{template.email.mailEnvelopeFrom || 'Not set'}</span
																>

																<span class="text-slate-500 dark:text-gray-400 font-medium"
																	>Subject:</span
																>
																<span class="text-pc-darkblue dark:text-white"
																	>{template.email.mailHeaderSubject || 'Not set'}</span
																>
															</div>
														{:else}
															<div class="text-sm text-gray-500 dark:text-gray-400">
																No email or API sender configured for this template
															</div>
														{/if}
													{:catch error}
														<div class="text-sm text-red-600 dark:text-red-400">
															Failed to load delivery details, go back a step to retry
														</div>
													{/await}
												</div>
											{/each}
										</div>
									</div>

									<!-- Schedule -->
									<div
										class="min-w-0 bg-white dark:bg-gray-900/40 p-4 sm:p-5 rounded-lg ring-1 ring-gray-200 dark:ring-gray-700 transition-colors duration-200"
									>
										<h3
											class="text-base font-semibold text-pc-darkblue dark:text-white mb-3 border-b border-gray-200 dark:border-gray-700 pb-2 transition-colors duration-200"
										>
											Schedule
										</h3>
										<div
											class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
										>
											<span class="text-slate-500 dark:text-gray-400 font-medium">Type:</span>
											<span class="text-pc-darkblue dark:text-white"
												>{scheduleOptions.find((o) => o.value === scheduleType)?.label ??
													scheduleType}</span
											>

											{#if scheduleType === 'basic'}
												<span class="text-slate-500 dark:text-gray-400 font-medium">Timezone:</span>
												<span class="text-pc-darkblue dark:text-white">{browserTimeZone()}</span>
											{/if}

											{#if scheduleType === 'basic'}
												<span class="text-slate-500 dark:text-gray-400 font-medium">Start:</span>
												<span
													class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
												>
													<Datetime value={formValues.sendStartAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.sendStartAt} /></span
													>
												</span>

												<span class="text-slate-500 dark:text-gray-400 font-medium">End:</span>
												<span
													class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
												>
													<Datetime value={formValues.sendEndAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.sendEndAt} /></span
													>
												</span>

												{#if spreadOption && spreadOption !== SPREAD_MANUAL}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Spread:</span>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														{spreadOptionMap.byValue(spreadOption)}
													</span>
												{/if}

												{#if formValues.jitterMin !== 0 || formValues.jitterMax !== 0}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Jitter:</span>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														{formValues.jitterMin} to {formValues.jitterMax} minutes
													</span>
												{/if}
											{:else if scheduleType === 'schedule'}
												{#if dailySlotData?.error}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Problem:</span
													>
													<span class="text-red-600 dark:text-red-400">{dailySlotData.error}</span>
												{/if}
												{#if dailySlotPreview}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Start:</span>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														<Datetime value={dailySlotPreview.start} />
														<span class="block text-xs"
															><RelativeTime value={dailySlotPreview.start} /></span
														>
													</span>

													<span class="text-slate-500 dark:text-gray-400 font-medium">End:</span>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														<Datetime value={dailySlotPreview.end} />
														<span class="block text-xs"
															><RelativeTime value={dailySlotPreview.end} /></span
														>
													</span>

													<span class="text-slate-500 dark:text-gray-400 font-medium"
														>Duration:</span
													>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														{dailySlotPreview.deliveryDays} delivery day{dailySlotPreview.deliveryDays !==
														1
															? 's'
															: ''}
													</span>
												{/if}

												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Active days:</span
												>
												<span
													class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
												>
													{formValues.constraintWeekDays.map((d) => dayMap[d]).join(', ') ||
														'None selected'}
												</span>

												{#if formValues.contraintStartTime && formValues.contraintEndTime}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Hours:</span>
													<span class="text-pc-darkblue dark:text-white">
														{formatClock(formValues.contraintStartTime)} - {formatClock(
															formValues.contraintEndTime
														)}
													</span>
												{/if}

												<!-- hours above are in this zone; start and end are in the browser zone -->
												<span class="text-slate-500 dark:text-gray-400 font-medium">Timezone:</span>
												<span class="text-pc-darkblue dark:text-white">
													{formValues.constraintTimeZone}
													{#if formValues.constraintTimeZone !== browserTimeZone()}
														<span class="block text-xs text-gray-500 dark:text-gray-400"
															>your browser is in {browserTimeZone()}</span
														>
													{/if}
												</span>

												{#if formValues.jitterMin !== 0 || formValues.jitterMax !== 0}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Jitter:</span>
													<span
														class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
													>
														{formValues.jitterMin} to {formValues.jitterMax} minutes
													</span>
												{/if}
											{/if}

											{#if formValues.scheduleAt}
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Schedule at:</span
												>
												<span
													class="text-pc-darkblue dark:text-gray-100 transition-colors duration-200"
												>
													<Datetime value={formValues.scheduleAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.scheduleAt} /></span
													>
												</span>
											{/if}

											{#if formValues.closeAt}
												<span class="text-slate-500 dark:text-gray-400 font-medium">Close at:</span>
												<span class="text-pc-darkblue dark:text-white">
													<Datetime value={formValues.closeAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.closeAt} /></span
													>
												</span>
											{/if}
										</div>
									</div>
								</div>

								<!-- Third Row: Data and privacy -->
								<div class="grid grid-cols-1 gap-4">
									<div
										class="min-w-0 bg-white dark:bg-gray-900/40 p-4 sm:p-5 rounded-lg ring-1 ring-gray-200 dark:ring-gray-700 transition-colors duration-200"
									>
										<h3
											class="text-base font-semibold text-pc-darkblue dark:text-white mb-3 border-b border-gray-200 dark:border-gray-700 pb-2 transition-colors duration-200"
										>
											Data and Privacy
										</h3>
										<div
											class="grid grid-cols-[minmax(6rem,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 text-sm [&>*]:min-w-0 [&>:nth-child(even)]:[overflow-wrap:anywhere]"
										>
											<ConditionalDisplay show="blackbox">
												<span class="text-slate-500 dark:text-gray-400 font-medium">Filtering:</span
												>
												<span class="text-pc-darkblue dark:text-white">
													{#if allowDenyType === 'none'}
														None
													{:else}
														{allowDenyType === 'allow' ? 'Allow-list' : 'Deny-list'}:
														{formValues.allowDeny.length
															? formValues.allowDeny.join(', ')
															: 'No groups selected'}
													{/if}
												</span>
											</ConditionalDisplay>

											<span class="text-slate-500 dark:text-gray-400 font-medium">Anonymous:</span>
											<span class="text-pc-darkblue dark:text-white"
												>{formValues.isAnonymous ? 'Enabled' : 'Disabled'}</span
											>

											<span class="text-slate-500 dark:text-gray-400 font-medium">Save Data:</span>
											<span class="text-pc-darkblue dark:text-white"
												>{formValues.isAnonymous
													? 'Disabled'
													: formValues.saveSubmittedData
														? 'Enabled'
														: 'Disabled'}</span
											>

											<ConditionalDisplay show="blackbox">
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Save Metadata:</span
												>
												<span class="text-pc-darkblue dark:text-white"
													>{formValues.isAnonymous
														? 'Disabled'
														: formValues.saveBrowserMetadata
															? 'Enabled'
															: 'Disabled'}</span
												>
											</ConditionalDisplay>

											{#if formValues.webhooks.length > 0}
												<span class="text-slate-500 dark:text-gray-400 font-medium">Webhooks:</span>
												<div class="text-pc-darkblue dark:text-white space-y-2">
													{#each formValues.webhooks as webhook, index}
														<div class="border-l-2 border-blue-400 pl-3 py-1">
															<div class="font-medium">
																{webhookMap.byKey(webhook.id) || 'Not selected'}
															</div>
															<div class="text-sm text-gray-600 dark:text-gray-400">
																Data Level: <span class="capitalize">{webhook.includeData}</span>
															</div>
															<div class="text-sm text-gray-600 dark:text-gray-400">
																Events: {webhook.events.length === webhookEventOptions.length
																	? 'All Events'
																	: webhook.events.length + ' selected'}
															</div>
														</div>
													{/each}
												</div>
											{/if}

											<ConditionalDisplay show="blackbox">
												{#if scriptsEnabled && formValues.scripts.length > 0}
													<span class="text-slate-500 dark:text-gray-400 font-medium">Scripts:</span
													>
													<div class="text-pc-darkblue dark:text-white space-y-2">
														{#each formValues.scripts as script, index}
															<div class="border-l-2 border-blue-400 pl-3 py-1">
																<div class="font-medium">
																	{scriptMap.byKey(script.id) || 'Not selected'}
																</div>
																<div class="text-sm text-gray-600 dark:text-gray-400">
																	Data Level: <span class="capitalize">{script.includeData}</span>
																</div>
																<div class="text-sm text-gray-600 dark:text-gray-400">
																	Events: {script.events.length === webhookEventOptions.length
																		? 'All Events'
																		: script.events.length + ' selected'}
																</div>
															</div>
														{/each}
													</div>
												{/if}
											</ConditionalDisplay>

											{#if formValues.denyPageValue}
												<span class="text-slate-500 dark:text-gray-400 font-medium">Deny Page:</span
												>
												<span class="text-pc-darkblue dark:text-white"
													>{formValues.denyPageValue}</span
												>
											{/if}

											{#if formValues.evasionPageValue}
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Evasion Page:</span
												>
												<span class="text-pc-darkblue dark:text-white"
													>{formValues.evasionPageValue}</span
												>
											{/if}

											{#if formValues.anonymizeAt}
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Anonymize all data at:</span
												>
												<span class="text-pc-darkblue dark:text-white">
													<Datetime value={formValues.anonymizeAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.anonymizeAt} /></span
													>
												</span>
											{/if}

											{#if formValues.dataAnonymizeAt}
												<span class="text-slate-500 dark:text-gray-400 font-medium"
													>Anonymize data at:</span
												>
												<span class="text-pc-darkblue dark:text-white">
													<Datetime value={formValues.dataAnonymizeAt} />
													<span class="block text-xs"
														><RelativeTime value={formValues.dataAnonymizeAt} /></span
													>
												</span>
											{/if}
										</div>
									</div>
								</div>
							</div>
						</div>
					</FormColumns>
				{/if}
				<FormError message={modalError} />
				<div
					data-modal-nav
					class="sticky bottom-0 z-20 -mx-4 sm:-mx-8 px-4 sm:px-8 py-4 mt-2 flex flex-wrap items-center justify-between gap-2 border-t-2 border-gray-200 dark:border-gray-700 bg-white dark:bg-gray-800 transition-colors duration-200"
				>
					{#if currentStep > 1}
						<button
							type="button"
							class="{wizardSecondaryButtonClass} max-sm:min-w-0 max-sm:px-3"
							onclick={previousStep}
						>
							<svg
								class="h-4 w-4"
								xmlns="http://www.w3.org/2000/svg"
								fill="none"
								viewBox="0 0 24 24"
								stroke="currentColor"
								aria-hidden="true"
							>
								<path
									stroke-linecap="round"
									stroke-linejoin="round"
									stroke-width="2"
									d="M15 19l-7-7 7-7"
								/>
							</svg>
							Previous
						</button>
					{:else}
						<div></div>
					{/if}

					<div class="flex items-center gap-2 ml-auto">
						<button
							type="button"
							class="{wizardSecondaryButtonClass} max-sm:min-w-0 max-sm:px-3"
							disabled={isSubmitting}
							onclick={closeModal}
						>
							Cancel
						</button>
						{#if currentStep < 5}
							<FormButton type="button" size="large" disabled={isValidatingName} onclick={nextStep}>
								{#if isValidatingName}
									Checking...
								{:else}
									Next
									<svg
										class="ml-1 h-4 w-4"
										xmlns="http://www.w3.org/2000/svg"
										fill="none"
										viewBox="0 0 24 24"
										stroke="currentColor"
										aria-hidden="true"
									>
										<path
											stroke-linecap="round"
											stroke-linejoin="round"
											stroke-width="2"
											d="M9 5l7 7-7 7"
										/>
									</svg>
								{/if}
							</FormButton>
						{:else}
							<FormButton size="large" {isSubmitting}>
								{modalMode === 'create' || modalMode === 'copy' ? 'Create' : 'Update'}
							</FormButton>
						{/if}
					</div>
				</div>
			</FormGrid>
		</div>
	</Modal>

	<!-- Recipient Preview Modal -->
	<Modal
		headerText="Recipients"
		visible={isRecipientModalVisible}
		onClose={() => (isRecipientModalVisible = false)}
	>
		<div class="p-4">
			<div class="mb-4">
				<p class="text-sm text-gray-600 dark:text-gray-400">
					Total: <span class="font-semibold text-pc-darkblue dark:text-white"
						>{formValues.selectedCount} recipients</span
					>
				</p>
			</div>

			<div class="space-y-4">
				{#each formValues.recipientGroups as groupName}
					{@const groupID = recipientGroupMap.byValue(groupName)}
					{@const recipients = recipientGroupRecipients[groupID] || []}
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
								<span>{groupName}</span>
							</summary>
							<div class="px-4 pb-4">
								{#if recipients.length > 0}
									<div class="space-y-1">
										{#each recipients as recipient}
											<div
												class="flex items-center justify-between py-2 px-3 rounded hover:bg-white dark:hover:bg-gray-700/50 transition-colors {recipient.scimSoftDeletedAt
													? 'opacity-50'
													: ''}"
												title={recipient.scimSoftDeletedAt
													? 'Disabled in the identity provider; excluded from this campaign'
													: ''}
											>
												<span
													class="text-sm text-gray-900 dark:text-gray-100 font-medium truncate flex-1"
												>
													{recipient.email}
													{#if recipient.scimSoftDeletedAt}
														<StatusBadge tone="neutral" title="Disabled through SCIM" class="ml-2"
															>Disabled</StatusBadge
														>
													{/if}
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
								{:else}
									<p class="text-sm text-gray-500 dark:text-gray-400 italic">
										Loading recipients...
									</p>
								{/if}
							</div>
						</details>
					</div>
				{/each}
			</div>
		</div>
	</Modal>

	<DeleteAlert
		list={['This will remove statistics related to the campaign and recipients']}
		name={deleteValues.name}
		onClick={() => onClickDelete(deleteValues.id)}
		confirm
		bind:isVisible={isDeleteAlertVisible}
	/>
	<DeleteAlert
		title="Delete campaigns"
		list={['This will remove statistics related to the campaigns and recipients']}
		name={`${$selection.size} campaign${$selection.size === 1 ? '' : 's'}`}
		onClick={onClickBulkDelete}
		confirm
		bind:isVisible={isBulkDeleteAlertVisible}
	/>
	<DeleteAlert
		title="Clear device codes"
		list={['All active device codes for this campaign will be deleted']}
		name={clearDeviceCodesValues.name}
		actionMessage="Clear all device codes for"
		permanent={false}
		onClick={() => onClickClearDeviceCodes(clearDeviceCodesValues.id)}
		bind:isVisible={isClearDeviceCodesAlertVisible}
	/>
	<AllowListingModal bind:this={allowListingModal} kind="campaign" />
</main>
