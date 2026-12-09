<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import { page } from '$app/stores';
	import Note from '$lib/components/Note.svelte';
	import { goto, afterNavigate, replaceState } from '$app/navigation';
	import { onDestroy, untrack } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import { companyColorOverride } from '$lib/store/companyColor';
	import HeadTitle from '$lib/components/HeadTitle.svelte';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import SettingsLoading from '$lib/components/SettingsLoading.svelte';
	import RadioOption from '$lib/components/RadioOption.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import TextareaField from '$lib/components/TextareaField.svelte';
	import FieldLabel from '$lib/components/form/FieldLabel.svelte';
	import Headline from '$lib/components/Headline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import Breadcrumb from '$lib/components/Breadcrumb.svelte';
	import TabBar from '$lib/components/TabBar.svelte';
	import Button from '$lib/components/Button.svelte';
	import Alert from '$lib/components/Alert.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import ScimModal from '$lib/components/modal/ScimModal.svelte';
	import CompanyReportTemplateModal from '$lib/components/modal/CompanyReportTemplateModal.svelte';
	import CompanyReportDeliveryModal from '$lib/components/modal/CompanyReportDeliveryModal.svelte';
	import CampaignDefaultsModal from '$lib/components/modal/CampaignDefaultsModal.svelte';
	import CampaignDefaultsStatus from '$lib/components/company/CampaignDefaultsStatus.svelte';
	import CompanyReportInboxModal from '$lib/components/modal/CompanyReportInboxModal.svelte';
	import ReportInboxStatus from '$lib/components/company/ReportInboxStatus.svelte';
	import CompanyReportDeliveryLog from '$lib/components/company/CompanyReportDeliveryLog.svelte';
	import CompanyCustomStats from '$lib/components/company/CompanyCustomStats.svelte';
	import CompanyPortalTab from '$lib/components/company/CompanyPortalTab.svelte';
	import PortalAdmins from '$lib/components/company/PortalAdmins.svelte';
	import PortalBranding from '$lib/components/company/PortalBranding.svelte';

	let companyId = $derived($page.params.id);
	// the last company this page showed, kept for the cleanup when the route has already changed
	let lastCompanyId = '';
	$effect.pre(() => {
		if (companyId) {
			lastCompanyId = companyId;
		}
	});

	let loaded = $state(false);
	let company = $state.raw(null);

	// default banner color used when a company has no custom color
	const DEFAULT_COMPANY_COLOR = '#1e3fa8';

	// general form
	let formValues = $state({
		name: '',
		comment: '',
		color: ''
	});
	let generalError = $state('');
	let isSaving = $state(false);
	// the persisted color, used to revert an unsaved live preview on leave
	let savedColor = '';

	// push the chosen color to the banner store for a live preview while editing
	// only once loaded so the banner keeps its own value until we have the form
	$effect.pre(() => {
		if (loaded && companyId) {
			companyColorOverride.set({ companyID: companyId, color: formValues.color });
		}
	});

	onDestroy(() => {
		// drop any unsaved preview, leaving the banner on the persisted color
		if (loaded) {
			companyColorOverride.set({ companyID: lastCompanyId, color: savedColor });
		} else {
			companyColorOverride.set(null);
		}
	});

	// auto-prune (saved on change, like display mode in settings)
	let autoPruneEnabled = $state(false);
	let isSavingAutoPrune = false;

	// SCIM status shown in the Integrations tab
	let scimStatus = $state('none'); // 'none' | 'disabled' | 'enabled'

	// report inbox shown in the Reporting tab, null when not configured
	let reportInbox = $state.raw(null);

	// whether PDF report generation is enabled globally; gates the Reports tab
	let reportPDFEnabled = $state(false);

	// report delivery status shown on the Report Delivery card, null while
	// unknown so no status is shown
	let reportDelivery = $state(null); // null | 'none' | 'disabled' | 'enabled'
	let reportDeliveryOnClose = $state(false);

	// modals
	let isScimModalVisible = $state(false);
	let isReportTemplateModalVisible = $state(false);
	let isReportDeliveryModalVisible = $state(false);
	let isCampaignDefaultsModalVisible = $state(false);
	let isReportInboxModalVisible = $state(false);
	let isExportAlertVisible = $state(false);
	let isDeleteAlertVisible = $state(false);

	// tabs
	const tabs = [
		{ id: 'general', label: 'General' },
		{ id: 'stats', label: 'Custom Stats' },
		{ id: 'integrations', label: 'Integrations' },
		{ id: 'reporting', label: 'Reporting' },
		{ id: 'reports', label: 'Reports' },
		{ id: 'portal', label: 'Portal' },
		{ id: 'portal-users', label: 'Portal Users' },
		{ id: 'portal-branding', label: 'Portal Branding' },
		{ id: 'data', label: 'Data' },
		{ id: 'danger', label: 'Danger Zone' }
	];
	let active = $state('general');

	// the page is kept when going from one company straight to another (back,
	// forward, a link), so everything is read again for the new id. Nothing of
	// the last company is shown meanwhile: loaded hides the tabs until then
	let openedID = null;
	const openCompany = async (id) => {
		if (openedID && loaded) {
			// drop an unsaved banner colour preview of the company left
			companyColorOverride.set({ companyID: openedID, color: savedColor });
		}
		openedID = id;
		loaded = false;
		company = null;
		generalError = '';
		autoPruneEnabled = false;
		scimStatus = 'none';
		reportInbox = null;
		reportDelivery = null;
		reportDeliveryOnClose = false;
		const hash = window.location.hash.replace('#', '');
		active = tabs.some((t) => t.id === hash) ? hash : 'general';
		await load();
		if (id !== companyId) return;
		loaded = true;
	};

	// writes the tab into the hash of the current history entry through the
	// router, keeping the page state
	const setHash = (id) => {
		const url = new URL(window.location.href);
		url.hash = id;
		replaceState(url, $page.state);
	};

	// a table of a tab writes its paging into the URL and drops the hash, so
	// the hash is put back and a reload opens the same tab
	$effect.pre(() => {
		if (loaded && $page.url && !window.location.hash && active !== 'general') {
			untrack(() => setHash(active));
		}
	});

	// a link or back and forward to this company with a tab in the hash opens
	// that tab. A hash that names no tab, or none, keeps the tab shown
	const openHashTab = () => {
		const hash = window.location.hash.replace('#', '');
		if (tabs.some((t) => t.id === hash)) active = hash;
	};
	afterNavigate(openHashTab);

	const selectTab = (id) => {
		active = id;
		// replace the current history entry instead of pushing a new one, so
		// switching tabs does not stack up history and the back button leaves
		// the page rather than walking back through each visited tab
		setHash(id);
	};

	const load = async () => {
		await Promise.all([
			loadCompany(),
			loadAutoPrune(),
			loadScimStatus(),
			loadReportInbox(),
			loadReportPDFEnabled(),
			loadReportDelivery()
		]);
	};

	// while the company is being deleted its state is read again until the
	// delete is done, then the page goes back to the list. Only the delete
	// state is taken, so nothing typed into a form is replaced
	const deletingRefreshEvery = 5000;
	let deletingTimer = null;
	let pageGone = false;
	let pollFailing = false;
	const pollDeleting = async () => {
		const id = companyId;
		const res = await api.company.getByID(id);
		if (id !== companyId) return;
		if (res.success) {
			company = {
				...company,
				deletingAt: res.data.deletingAt,
				deleteFailure: res.data.deleteFailure
			};
			pollFailing = false;
			return;
		}
		if (res.statusCode === 404) {
			goto('/company');
			return;
		}
		if (!pollFailing) {
			addToast('Failed to get company', 'Error');
		}
		pollFailing = true;
	};
	const watchDeleting = (deleting) => {
		if (pageGone || !deleting) {
			clearTimeout(deletingTimer);
			deletingTimer = null;
			return;
		}
		if (deletingTimer) return;
		deletingTimer = setTimeout(async () => {
			await pollDeleting();
			deletingTimer = null;
			watchDeleting(!!company?.deletingAt);
		}, deletingRefreshEvery);
	};
	$effect(() => {
		const deleting = !!company?.deletingAt;
		untrack(() => watchDeleting(deleting));
	});
	onDestroy(() => {
		pageGone = true;
		clearTimeout(deletingTimer);
		deletingTimer = null;
	});

	const loadReportPDFEnabled = async () => {
		try {
			const res = await api.option.get('report_pdf_enabled');
			reportPDFEnabled = res.success && res.data?.value === 'true';
		} catch (_) {
			reportPDFEnabled = false;
		}
	};

	const loadCompany = async () => {
		try {
			const id = companyId;
			const res = await api.company.getByID(id);
			if (id !== companyId) return;
			if (!res.success) {
				throw res.error;
			}
			company = res.data;
			formValues.name = company.name || '';
			formValues.comment = company.comment || '';
			formValues.color = company.color || '';
			savedColor = formValues.color;
		} catch (e) {
			addToast('Failed to get company', 'Error');
			console.error('failed to get company', e);
		}
	};

	const loadAutoPrune = async () => {
		try {
			const id = companyId;
			const res = await api.company.getAutoPrune(id);
			if (id !== companyId) return;
			autoPruneEnabled = res.success && res.data?.enabled === true;
		} catch (_) {
			autoPruneEnabled = false;
		}
	};

	const loadReportInbox = async () => {
		try {
			const id = companyId;
			const res = await api.company.reportInbox.getByCompanyID(id);
			if (id !== companyId) return;
			if (res && res.success && res.data) {
				reportInbox = res.data;
			} else if (res && res.statusCode === 404) {
				reportInbox = null;
			}
		} catch (_) {
			// keep the last known status
		}
	};

	const loadReportDelivery = async () => {
		try {
			const id = companyId;
			const res = await api.company.reportConfig.getByCompanyID(id);
			if (id !== companyId) return;
			if (res && res.success && res.data) {
				reportDelivery = res.data.enabled ? 'enabled' : 'disabled';
				reportDeliveryOnClose = !!res.data.sendOnFinish;
			} else if (res && res.statusCode === 404) {
				reportDelivery = 'none';
				reportDeliveryOnClose = false;
			}
		} catch (_) {
			// keep the last known status
		}
	};

	// the dialog can save or delete the config, so read it again once it closes
	let wasReportDeliveryModalVisible = false;
	$effect.pre(() => {
		const visible = isReportDeliveryModalVisible;
		untrack(() => {
			if (wasReportDeliveryModalVisible && !visible) {
				loadReportDelivery();
			}
			wasReportDeliveryModalVisible = visible;
		});
	});

	const loadScimStatus = async () => {
		try {
			const id = companyId;
			const res = await api.company.scim.getByCompanyID(id);
			if (id !== companyId) return;
			if (res.success && res.data) {
				scimStatus = res.data.enabled ? 'enabled' : 'disabled';
			} else {
				scimStatus = 'none';
			}
		} catch (_) {
			scimStatus = 'none';
		}
	};

	const onSaveGeneral = async () => {
		generalError = '';
		isSaving = true;
		try {
			const res = await api.company.update(
				companyId,
				formValues.name,
				formValues.comment,
				formValues.color
			);
			if (!res.success) {
				generalError = res.error;
				return;
			}
			addToast('Company updated', 'Success');
			await loadCompany();
		} catch (e) {
			addToast('Failed to update company', 'Error');
			console.error('failed to update company', e);
		} finally {
			isSaving = false;
		}
	};

	const setAutoPrune = async (enabled) => {
		if (enabled === autoPruneEnabled) {
			return;
		}
		isSavingAutoPrune = true;
		try {
			const res = await api.company.setAutoPrune(companyId, enabled);
			if (res.success) {
				autoPruneEnabled = enabled;
				addToast('Auto-prune setting updated', 'Success');
			} else {
				addToast('Failed to save auto-prune setting', 'Error');
			}
		} catch (e) {
			addToast('Failed to save auto-prune setting', 'Error');
			console.error('failed to save auto-prune', e);
		} finally {
			isSavingAutoPrune = false;
		}
	};

	const onConfirmExport = async () => {
		try {
			showIsLoading();
			api.company.export(companyId);
			isExportAlertVisible = false;
			return { success: true };
		} catch (e) {
			addToast('Failed to export company events', 'Error');
			console.error('failed to export company events', e);
			return { success: false, error: e };
		} finally {
			hideIsLoading();
		}
	};

	const onConfirmDelete = async () => {
		const res = await api.company.delete(companyId);
		if (res.success) {
			addToast('Company is being deleted', 'Success');
			goto('/company');
		}
		return res;
	};

	// texts leave out programs in the modes that hide them
	let showPrograms = $derived(showsSimulation($displayMode));

	$effect.pre(() => {
		if (companyId && companyId !== openedID) {
			const id = companyId;
			untrack(() => openCompany(id));
		}
	});
</script>

<svelte:window onhashchange={openHashTab} />
<HeadTitle title={company ? company.name : 'Company'} />
<main>
	{#if !loaded}
		<SettingsLoading />
	{:else}
		<Breadcrumb
			crumbs={[{ label: 'Companies', href: '/company' }, { label: company?.name ?? '' }]}
		/>
		<Headline docSlug="companies" preserveCase>{company?.name ?? 'Company'}</Headline>
		{#if company?.deletingAt && company?.deleteFailure}
			<Note id="company-delete-waiting">
				The delete is waiting: {company.deleteFailure}. Remove it and the delete continues on its
				own.
			</Note>
		{:else if company?.deletingAt}
			<Note id="company-deleting-note">
				This company is being deleted in the background with everything in it and can not be changed
				meanwhile. A step that fails is tried again about every 10 minutes.
			</Note>
		{/if}

		<TabBar items={tabs} {active} label="Company sections" onselect={(id) => selectTab(id)} />

		<!-- a company being deleted can not be changed, every control is off -->
		<fieldset class="pb-8 min-w-0" disabled={!!company?.deletingAt}>
			{#if active === 'general'}
				<div class="flex flex-wrap items-start gap-6">
					<SettingsCard title="Company Details" widthClass="w-full lg:w-[34rem]">
						<form
							onsubmit={(e) => {
								e.preventDefault();
								onSaveGeneral();
							}}
							class="flex flex-col flex-1"
						>
							<TextField
								id="company-name"
								required
								width="full"
								minLength={1}
								maxLength={64}
								bind:value={formValues.name}>Company name</TextField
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
							<div class="flex flex-col py-2">
								<label for="company-color" class="flex">
									<FieldLabel optional>Banner color</FieldLabel>
								</label>
								<p class="text-gray-600 dark:text-gray-300 text-sm mb-3">
									Tints the banner and frame shown while viewing as this company, making it easier
									to recognize which company you are working in.
								</p>
								<div class="flex flex-wrap items-center gap-3">
									<input
										type="color"
										aria-label="Pick banner color"
										value={formValues.color || DEFAULT_COMPANY_COLOR}
										oninput={(e) => (formValues.color = e.currentTarget.value)}
										class="pc-focus h-9 w-12 rounded-md border border-gray-300 dark:border-gray-700 bg-transparent cursor-pointer"
									/>
									<input
										id="company-color"
										type="text"
										bind:value={formValues.color}
										placeholder={DEFAULT_COMPANY_COLOR}
										maxlength="7"
										aria-describedby={formValues.color ? undefined : 'company-color-state'}
										class="w-32 py-2 px-3 rounded-md font-mono text-sm text-slate-800 dark:text-gray-300 border border-transparent dark:border-gray-700/60 bg-grayblue-light dark:bg-gray-900/60 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 transition-colors duration-200"
									/>
									{#if formValues.color}
										<button
											type="button"
											onclick={() => (formValues.color = '')}
											class="pc-focus rounded text-sm text-gray-500 dark:text-gray-400 hover:text-cta-blue dark:hover:text-highlight-blue transition-colors"
										>
											Reset to default
										</button>
									{:else}
										<span id="company-color-state" class="text-sm text-gray-500 dark:text-gray-400"
											>Default color</span
										>
									{/if}
								</div>
							</div>
							<FormError message={generalError} />
							<div class="mt-6 flex justify-end">
								<FormButton size="medium" isSubmitting={isSaving}>Save changes</FormButton>
							</div>
						</form>
					</SettingsCard>

					<!-- right column, stacks the smaller cards beside the details form -->
					<div class="flex flex-col gap-6 w-full sm:w-96">
						<SettingsCard
							widthClass="w-full"
							title="Automatically Prune Orphaned Recipients"
							description="Choose whether orphaned recipients are removed automatically. Changes are saved right away."
						>
							<div class="space-y-2">
								<RadioOption
									checked={autoPruneEnabled}
									label="Enabled"
									description="Orphaned recipients are deleted automatically each hour"
									onchange={() => setAutoPrune(true)}
								/>
								<RadioOption
									checked={!autoPruneEnabled}
									label="Disabled"
									description="Orphaned recipients are kept until manually deleted"
									onchange={() => setAutoPrune(false)}
								/>
							</div>
						</SettingsCard>

						<SettingsCard
							widthClass="w-full"
							title="Campaign Defaults"
							description="Values a new campaign for this company starts with."
						>
							<div class="mt-2">
								<CampaignDefaultsStatus {companyId} modalVisible={isCampaignDefaultsModalVisible} />
							</div>
							{#snippet footer()}
								<FormButton size="medium" onclick={() => (isCampaignDefaultsModalVisible = true)}
									>Configure</FormButton
								>
							{/snippet}
						</SettingsCard>
					</div>
				</div>
			{:else if active === 'stats'}
				<CompanyCustomStats {companyId} />
			{:else if active === 'integrations'}
				<div class="flex flex-wrap gap-6">
					<SettingsCard
						title="SCIM Provisioning"
						description="Automatically provision recipients from your identity provider."
					>
						<div class="text-sm flex items-center gap-2 mt-2">
							<span class="text-gray-500 dark:text-gray-400">Status</span>
							<StatusBadge tone={scimStatus === 'enabled' ? 'success' : 'neutral'}>
								{scimStatus === 'enabled'
									? 'Enabled'
									: scimStatus === 'disabled'
										? 'Disabled'
										: 'Not configured'}
							</StatusBadge>
						</div>
						{#snippet footer()}
							<FormButton size="medium" onclick={() => (isScimModalVisible = true)}
								>Configure SCIM</FormButton
							>
						{/snippet}
					</SettingsCard>
				</div>
			{:else if active === 'reporting'}
				<div class="flex flex-wrap gap-6">
					<SettingsCard
						title="Reporting Inbox"
						description="Set up automated report tracking with Microsoft 365."
					>
						<div class="mt-2">
							<ReportInboxStatus inbox={reportInbox} />
						</div>
						{#snippet footer()}
							<FormButton size="medium" onclick={() => (isReportInboxModalVisible = true)}
								>{reportInbox ? 'Manage' : 'Configure'}</FormButton
							>
						{/snippet}
					</SettingsCard>
				</div>
			{:else if active === 'reports'}
				{#if !reportPDFEnabled}
					<Note boxed class="max-w-xl">
						PDF report generation is disabled. Enable it under Settings → PDF Reports to configure
						report templates and delivery.
					</Note>
				{:else}
					<div class="flex flex-wrap gap-6">
						<SettingsCard
							title="Report Template"
							description="Override the global report template for this company."
						>
							{#snippet footer()}
								<FormButton size="medium" onclick={() => (isReportTemplateModalVisible = true)}
									>Edit template</FormButton
								>
							{/snippet}
						</SettingsCard>

						<SettingsCard
							title="Report Delivery"
							description="Email the campaign report PDF to a recipient group, on demand or when a campaign is closed.{showPrograms
								? ' Programs with an automated report use it too.'
								: ''}"
						>
							{#if reportDelivery}
								<div class="text-sm mt-2 space-y-1">
									<div class="flex items-center gap-2">
										<span class="text-gray-500 dark:text-gray-400">Status</span>
										<StatusBadge tone={reportDelivery === 'enabled' ? 'success' : 'neutral'}>
											{reportDelivery === 'enabled'
												? 'Enabled'
												: reportDelivery === 'disabled'
													? 'Disabled'
													: 'Not configured'}
										</StatusBadge>
									</div>
									{#if reportDelivery === 'enabled'}
										<div class="flex items-center gap-2">
											<span class="text-gray-500 dark:text-gray-400">On finish</span>
											<StatusBadge tone={reportDeliveryOnClose ? 'success' : 'neutral'}>
												{reportDeliveryOnClose ? 'Sends report' : 'Off'}
											</StatusBadge>
										</div>
									{/if}
								</div>
							{/if}
							{#snippet footer()}
								<FormButton size="medium" onclick={() => (isReportDeliveryModalVisible = true)}
									>Configure</FormButton
								>
							{/snippet}
						</SettingsCard>
					</div>

					<div class="mt-8">
						<SubHeadline>Delivery log</SubHeadline>
						<p class="text-gray-600 dark:text-gray-300 text-sm mt-1 mb-4">
							Report deliveries for this company, automatic and on demand, including skipped ones.
						</p>
						<CompanyReportDeliveryLog {companyId} />
					</div>
				{/if}
			{:else if active === 'portal'}
				{#if company}
					<CompanyPortalTab {company} />
				{/if}
			{:else if active === 'portal-users'}
				<PortalAdmins {companyId} />
			{:else if active === 'portal-branding'}
				<PortalBranding {companyId} />
			{:else if active === 'data'}
				<div class="flex flex-wrap gap-6">
					<SettingsCard
						title="Export"
						description="Download a ZIP with all company data, recipients, and campaign events."
					>
						{#snippet footer()}
							<FormButton size="medium" onclick={() => (isExportAlertVisible = true)}
								>Export data</FormButton
							>
						{/snippet}
					</SettingsCard>
				</div>
			{:else if active === 'danger'}
				<div class="flex flex-wrap gap-6">
					<SettingsCard
						title="Delete Company"
						description="Permanently removes this company and all of its domains, campaigns, and recipients. This cannot be undone."
					>
						{#snippet footer()}
							<Button
								variant="danger-outline"
								type="button"
								onclick={() => (isDeleteAlertVisible = true)}>Delete</Button
							>
						{/snippet}
					</SettingsCard>
				</div>
			{/if}
		</fieldset>
	{/if}

	<ScimModal bind:visible={isScimModalVisible} {company} />
	<CompanyReportTemplateModal bind:visible={isReportTemplateModalVisible} {company} />
	<CompanyReportDeliveryModal bind:visible={isReportDeliveryModalVisible} {company} />
	<CampaignDefaultsModal bind:visible={isCampaignDefaultsModalVisible} {company} />
	<CompanyReportInboxModal
		bind:visible={isReportInboxModalVisible}
		{company}
		onchange={(config) => (reportInbox = config)}
	/>

	<Alert
		headline="Export company data"
		bind:visible={isExportAlertVisible}
		onConfirm={onConfirmExport}
	>
		<div>
			<p class="mb-4">Are you sure you want to export all data for:</p>
			<div class="bg-gray-50 dark:bg-gray-700 p-3 rounded mb-4">
				<p class="font-medium">{company?.name}</p>
			</div>
			<p class="text-sm text-gray-500">
				This will download a ZIP file containing all company data, recipients, and campaign events.
			</p>
		</div>
	</Alert>

	<DeleteAlert
		list={[
			'All data related to the company such as domains, campaigns, recipients will be lost',
			...(showPrograms ? ['Programs and their results will be lost'] : [])
		]}
		name={company?.name}
		onClick={onConfirmDelete}
		confirm
		bind:isVisible={isDeleteAlertVisible}
	/>
</main>
