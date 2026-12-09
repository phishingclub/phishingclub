<script>
	import { untrack } from 'svelte';
	import { addToast } from '$lib/store/toast';
	import Modal from '../Modal.svelte';
	import FormSection from '../form/FormSection.svelte';
	import FormError from '../FormError.svelte';
	import FormGrid from '../FormGrid.svelte';
	import FormFooter from '../FormFooter.svelte';
	import Note from '../Note.svelte';
	import PortalPolicyField from '../company/PortalPolicyField.svelte';
	import TextFieldMultiSelect from '../TextFieldMultiSelect.svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { fetchAllRows } from '$lib/utils/api-utils';
	import { BiMap } from '$lib/utils/maps.js';
	import {
		policyFields,
		inheritedValue,
		effectivePolicy,
		PORTAL_POLICY_FIELDS
	} from '$lib/utils/portalPolicy.js';

	/** @type {{ visible?: boolean, company?: { id: string, name: string } | null, isGlobal?: boolean, onsaved?: (policy: any) => void }} */
	let {
		visible = $bindable(),
		company = null,
		// when true the window edits the global policy
		isGlobal = false,
		onsaved = () => {}
	} = $props();
	if (visible === undefined) visible = false;

	const companyId = $derived(isGlobal ? null : (company?.id ?? null));
	const ready = $derived(isGlobal || !!company);

	// the stored row of this level, every field present, null when not set
	let stored = policyFields(null);
	// the stored global row, used on a company for what an unset field uses
	let globalRow = $state.raw(null);
	let form = $state(policyFields(null));
	let isLoading = $state(false);
	let isSaving = $state(false);
	let formError = $state('');
	// false when PDF reports are off for the install, null when not known
	let reportsOn = $state(null);
	// the filters this level can pick: global ones and, on a company, its own
	let filters = $state.raw([]);
	// network: null follows the default type, none sets no filter, allow or
	// deny picks lists of that type by name. With the default type, picked
	// lists are this level's own and no lists follow the default lists
	let netMode = $state(null);
	let netNames = $state([]);
	let lastNetMode = $state(null);

	const reset = () => {
		stored = policyFields(null);
		globalRow = null;
		form = policyFields(null);
		formError = '';
		filters = [];
		netMode = null;
		netNames = [];
		lastNetMode = null;
	};

	const filterByID = (id) => filters.find((f) => f.id === id);
	// the mode of a stored list: null when not set, none when empty, else the
	// type of its lists
	const modeOf = (ids) => {
		if (!Array.isArray(ids)) return null;
		if (!ids.length) return 'none';
		return ids.some((id) => filterByID(id)?.allowed === false) ? 'deny' : 'allow';
	};

	const load = async () => {
		isLoading = true;
		formError = '';
		try {
			const [own, global, reports, lists] = await Promise.all([
				api.portal.policy.get(companyId),
				isGlobal ? null : api.portal.policy.get(null),
				api.option.get('report_pdf_enabled'),
				fetchAllRows((options) => api.allowDeny.getAllOverview(options, companyId))
			]);
			filters = lists ?? [];
			reportsOn = reports?.success ? reports.data?.value === 'true' : null;
			if (!own?.success) {
				formError = own?.error ?? 'Failed to load the portal policy';
				return;
			}
			stored = policyFields(own.data?.policy);
			globalRow = global?.success ? (global.data?.policy ?? null) : null;
			form = { ...stored };
			const storedMode = modeOf(stored.allowDenyIDs);
			const defaultMode = modeOf(inheritedValue('allowDenyIDs', globalRow, isGlobal));
			netMode = storedMode === defaultMode ? null : storedMode;
			lastNetMode = storedMode ?? defaultMode;
			netNames = (stored.allowDenyIDs ?? []).map((id) => filterByID(id)?.name).filter(Boolean);
		} catch (e) {
			console.error('failed to load portal policy', e);
			formError = 'Failed to load the portal policy';
		} finally {
			isLoading = false;
		}
	};

	const eff = $derived(effectivePolicy(form, globalRow, isGlobal));
	const timesLocked = $derived(eff.resultsDetail !== 'named');
	const clientLocked = $derived(!eff.showEventTimes);

	const inh = (field, g) => inheritedValue(field, g, isGlobal);

	const netInherited = $derived(inh('allowDenyIDs', globalRow));
	const netInheritedMode = $derived(modeOf(netInherited));
	// the type shown: this level's own, else the default type
	const netShown = $derived(netMode ?? netInheritedMode);
	const netMap = $derived(
		BiMap.FromArrayOfObjects(
			filters.filter((f) => (netShown === 'deny' ? f.allowed === false : f.allowed === true))
		)
	);
	// the default lists, named while the default type is picked without lists
	const netDefaultNames = $derived(
		netMode === null && !netNames.length
			? (netInherited ?? []).map((id) => filterByID(id)?.name).filter(Boolean)
			: []
	);
	const NET_LIST_ERROR = 'Select one or more filters, or pick None';
	const networkOptions = [
		{ label: 'None', value: 'none' },
		{ label: 'Allow', value: 'allow' },
		{ label: 'Deny', value: 'deny' }
	];

	const yesNo = [
		{ label: 'Yes', value: true },
		{ label: 'No', value: false }
	];
	const campaignDetailOptions = [
		{ label: 'Off', value: 'off' },
		{ label: 'After close', value: 'afterClose' },
		{ label: 'Always', value: 'always' }
	];
	const detailOptions = [
		{ label: 'Aggregate', value: 'aggregate', description: 'Totals and rates' },
		{ label: 'Grouped', value: 'grouped', description: 'Plus results by group' },
		{ label: 'Named', value: 'named', description: 'Plus results per person' }
	];

	// every field goes back to Default; saved with Save
	const resetAll = () => {
		const next = { ...form };
		for (const f of PORTAL_POLICY_FIELDS) next[f] = null;
		form = next;
		netMode = null;
		netNames = [];
	};
	const anySet = $derived(
		netMode !== null ||
			netNames.length > 0 ||
			PORTAL_POLICY_FIELDS.some(
				(f) => f !== 'allowDenyIDs' && form[f] !== null && form[f] !== undefined
			)
	);

	const onSave = async () => {
		formError = '';
		isSaving = true;
		try {
			if ((netMode === 'allow' || netMode === 'deny') && !netNames.length) {
				formError = NET_LIST_ERROR;
				return;
			}
			const body = { ...form };
			// a value equal to the default follows the default
			for (const f of PORTAL_POLICY_FIELDS) {
				if (f !== 'allowDenyIDs' && body[f] === inh(f, globalRow)) body[f] = null;
			}
			const picked = netNames.map((name) => netMap.byValue(name)).filter(Boolean);
			body.allowDenyIDs =
				netMode === 'none'
					? []
					: netMode !== null || (netShown !== 'none' && picked.length)
						? picked
						: null;
			// a dependent field that its parent turns off can not be on, the
			// server refuses it, so a stored Yes is dropped to inherit
			if (timesLocked && body.showEventTimes === true) body.showEventTimes = null;
			if (clientLocked && body.showEventClient === true) body.showEventClient = null;
			// the portal switch and login host belong to a company and are set
			// on its access card, so they are kept as stored
			if (isGlobal) {
				delete body.enabled;
				delete body.domainID;
				delete body.useSharedHost;
			} else {
				body.enabled = stored.enabled;
				body.domainID = stored.domainID;
				body.useSharedHost = stored.useSharedHost;
			}
			const res = await api.portal.policy.upsert(companyId, body);
			if (!res?.success) {
				formError = res?.error ?? 'Failed to save the portal policy';
				return;
			}
			addToast('Portal policy saved', 'Success');
			onsaved?.(res.data);
			visible = false;
		} catch (e) {
			console.error('failed to save portal policy', e);
			addToast('Failed to save the portal policy', 'Error');
		} finally {
			isSaving = false;
		}
	};

	$effect.pre(() => {
		if (visible && ready) untrack(() => load());
	});

	$effect.pre(() => {
		if (!visible) untrack(() => reset());
	});

	// another type drops the picked lists, as on assets and campaigns
	$effect.pre(() => {
		if (!isLoading && netShown !== lastNetMode) {
			lastNetMode = netShown;
			netNames = [];
		}
	});

	$effect.pre(() => {
		if (netNames.length && formError === NET_LIST_ERROR) formError = '';
	});
</script>

<Modal
	headerText={isGlobal ? 'Default portal policy' : 'Portal policy'}
	bind:visible
	isSubmitting={isSaving}
>
	{#if isLoading}
		<!-- wide enough for the three results detail choices on one row -->
		<div class="w-[744px] max-w-full flex items-center justify-center py-10">
			<p class="text-gray-500 dark:text-gray-400">Loading...</p>
		</div>
	{:else}
	<FormGrid onsubmit={onSave} isSubmitting={isSaving} novalidate>
		<div class="w-[744px] max-w-full py-4 sm:p-6 space-y-6">
			<FormSection title="Results">
				<PortalPolicyField
					id="portal-policy-results-detail"
					label="Results detail"
					toolTipText="How far down results go. Anonymous campaigns and programs only ever show group sizes."
					options={detailOptions}
					disabled={isSaving}
					bind:value={form.resultsDetail}
					inherited={inh('resultsDetail', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-event-times"
					label="Show event times?"
					toolTipText="A timeline of when each person opened, clicked and submitted."
					options={yesNo}
					disabled={isSaving}
					locked={timesLocked}
					lockText="Needs results detail Named."
					bind:value={form.showEventTimes}
					inherited={inh('showEventTimes', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-event-client"
					label="Show IP and user agent?"
					toolTipText="The IP address and browser of each event."
					options={yesNo}
					disabled={isSaving}
					locked={clientLocked}
					lockText="Needs event times shown."
					bind:value={form.showEventClient}
					inherited={inh('showEventClient', globalRow)}
				/>
			</FormSection>

			<FormSection title="Pages">
				<PortalPolicyField
					id="portal-policy-upcoming"
					label="Show upcoming?"
					toolTipText="Scheduled campaigns and programs with their dates, and who a program sends to next."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.showUpcoming}
					inherited={inh('showUpcoming', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-test-campaigns"
					label="Show test campaigns?"
					toolTipText="Test campaigns of the company, with the same results rules as other campaigns."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.showTestCampaigns}
					inherited={inh('showTestCampaigns', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-campaign-details"
					label="Campaign details"
					toolTipText="The emails with subject, sender and preview, the pages and the phishing domains of a campaign. Never the sender settings or lure links."
					options={campaignDetailOptions}
					disabled={isSaving}
					bind:value={form.campaignDetails}
					inherited={inh('campaignDetails', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-allow-listing"
					label="Allow listing"
					toolTipText="What to add to the mail filter for a campaign or program: MAIL FROM domains, sending IPs and simulation URLs. Never template names or sender settings."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.allowListing}
					inherited={inh('allowListing', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-programs"
					label="Show programs?"
					toolTipText="Programs and their results."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.viewPrograms}
					inherited={inh('viewPrograms', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-recipients"
					label="Show recipients and groups?"
					toolTipText="The recipient and group lists of the company."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.viewRecipients}
					inherited={inh('viewRecipients', globalRow)}
				/>
				<PortalPolicyField
					id="portal-policy-reports"
					label="Allow report PDFs?"
					toolTipText="Download campaign and program report PDFs. Needs PDF reports turned on under Settings."
					options={yesNo}
					disabled={isSaving}
					bind:value={form.downloadReports}
					inherited={inh('downloadReports', globalRow)}
				/>
				{#if reportsOn === false}
					<Note class="-mt-1" id="portal-policy-reports-off">
						PDF reports are off under Settings.
					</Note>
				{/if}
			</FormSection>

			<FormSection title="Network">
				<PortalPolicyField
					id="portal-policy-network"
					label="Filtering"
					toolTipText="Allow or deny filters from Filters. Blocked visitors can not sign in and are signed out."
					options={networkOptions}
					disabled={isSaving}
					bind:value={netMode}
					inherited={netInheritedMode}
				/>
				{#if netShown === 'allow' || netShown === 'deny'}
					<TextFieldMultiSelect
						id="portal-policy-network-lists"
						toolTipText={isGlobal ? 'Global filters' : 'Global filters and filters of this company'}
						bind:value={netNames}
						options={Array.from(netMap.values())}>Filters</TextFieldMultiSelect
					>
					{#if netDefaultNames.length}
						<Note class="-mt-1" id="portal-policy-network-default">
							Default filters: {netDefaultNames.join(', ')}
						</Note>
					{/if}
				{/if}
			</FormSection>

			<FormError message={formError} />
		</div>
		<FormFooter closeModal={() => (visible = false)} isSubmitting={isSaving}>
			<button
				type="button"
				id="portal-policy-reset-all"
				class="mr-auto pc-focus rounded-sm text-sm font-medium text-cta-blue dark:text-highlight-blue hover:underline disabled:opacity-50 disabled:no-underline"
				disabled={isSaving || !anySet}
				onclick={resetAll}>Use default for all</button
			>
		</FormFooter>
	</FormGrid>
	{/if}
</Modal>
