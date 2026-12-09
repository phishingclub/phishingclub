<script>
	import { displayMode, showsSimulation } from '$lib/store/displayMode';
	import ConditionalDisplay from '$lib/components/ConditionalDisplay.svelte';
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import { hideIsLoading, showIsLoading } from '$lib/store/loading';
	import SettingsCard from '$lib/components/SettingsCard.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Button from '$lib/components/Button.svelte';
	import ActionButton from '$lib/components/ActionButton.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import InstalledResourceBadge from '$lib/components/InstalledResourceBadge.svelte';
	import Alert from '$lib/components/Alert.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Editor from '$lib/components/editor/Editor.svelte';
	import CompanyReportDeliveryModal from '$lib/components/modal/CompanyReportDeliveryModal.svelte';
	import ReportPreviewPDF from '$lib/components/ReportPreviewPDF.svelte';
	import Form from '$lib/components/Form.svelte';
	import FormButton from '$lib/components/FormButton.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import {
		programReportSampleData,
		programReportCategories,
		reportRowKind,
		reportApiKind
	} from '$lib/utils/programReportSample.js';

	let loaded = $state(false);

	// seconds a page screenshot waits after the page has loaded
	let screenshotWait = $state(0);
	let screenshotWaitError = $state('');

	// PDF reports
	let isReportPDFEnabled = $state(false);
	let isReportPDFEnableModalVisible = $state(false);
	let isTogglingReportPDF = $state(false);

	// global default report delivery. it only holds default fields and can not
	// be enabled, so the card shows whether defaults are configured, null while
	// unknown
	let isReportDeliveryModalVisible = $state(false);
	let hasReportDeliveryDefaults = $state(null);

	// report template
	let isReportTemplateModalVisible = $state(false);
	let reportTemplateContent = $state('');
	let reportTemplateID = $state(null);
	let reportTemplateError = $state('');
	let isReportTemplateSubmitting = $state(false);
	// the phishing, training and program reports are separate templates; edit one at a time
	let reportRows = [];
	let reportKind = $state('phishing'); // 'phishing' | 'training' | 'program'
	let reportEditor = $state.raw();
	let isUseDefaultAlertVisible = $state(false);

	onMount(async () => {
		showIsLoading();
		try {
			await Promise.all([
				refreshReportPDFEnabled(),
				loadReportDeliveryDefaults(),
				loadScreenshotWait()
			]);
		} finally {
			loaded = true;
			hideIsLoading();
		}
	});

	const loadReportDeliveryDefaults = async () => {
		try {
			const res = await api.company.reportConfig.getByCompanyID(null);
			if (res && res.success && res.data) {
				hasReportDeliveryDefaults = true;
			} else if (res && res.statusCode === 404) {
				hasReportDeliveryDefaults = false;
			}
		} catch (_) {
			// keep the last known state
		}
	};

	// the dialog can save or delete the defaults, so read them again once it closes
	let wasReportDeliveryModalVisible = false;
	$effect(() => {
		const visible = isReportDeliveryModalVisible;
		if (wasReportDeliveryModalVisible && !visible) {
			loadReportDeliveryDefaults();
		}
		wasReportDeliveryModalVisible = visible;
	});

	const loadScreenshotWait = async () => {
		const res = await api.option.get('report_screenshot_wait_seconds');
		if (res.success) {
			screenshotWait = Number(res.data?.value ?? 0) || 0;
		}
	};

	const onSaveScreenshotWait = async () => {
		screenshotWaitError = '';
		try {
			const res = await api.option.set('report_screenshot_wait_seconds', String(screenshotWait));
			if (!res.success) {
				screenshotWaitError = res.error;
				return;
			}
			addToast('Settings updated', 'Success');
		} catch (e) {
			addToast('Failed to update settings', 'Error');
			console.error('failed to update report screenshot wait', e);
		}
	};

	const refreshReportPDFEnabled = async () => {
		const response = await api.option.get('report_pdf_enabled');
		isReportPDFEnabled = response.success && response.data?.value === 'true';
	};

	const onClickReportPDFToggle = () => {
		if (isReportPDFEnabled) {
			onDisableReportPDF();
		} else {
			isReportPDFEnableModalVisible = true;
		}
	};

	const onDisableReportPDF = async () => {
		isTogglingReportPDF = true;
		try {
			const response = await api.option.set('report_pdf_enabled', 'false');
			if (response.success) {
				isReportPDFEnabled = false;
				addToast('PDF reports disabled', 'Success');
			} else {
				addToast(response.error || 'Failed to update setting', 'Error');
			}
		} catch (e) {
			addToast('Failed to update setting', 'Error');
		} finally {
			isTogglingReportPDF = false;
		}
	};

	const onConfirmEnableReportPDF = async () => {
		isTogglingReportPDF = true;
		try {
			const response = await api.option.set('report_pdf_enabled', 'true');
			if (response.success) {
				isReportPDFEnabled = true;
				isReportPDFEnableModalVisible = false;
				addToast('PDF reports enabled', 'Success');
			} else {
				addToast(response.error || 'Failed to update setting', 'Error');
			}
		} catch (e) {
			addToast('Failed to update setting', 'Error');
		} finally {
			isTogglingReportPDF = false;
		}
	};

	const openReportTemplateModal = async () => {
		try {
			showIsLoading();
			reportTemplateError = '';
			reportKind = 'phishing';
			reportDrafts = {};
			const response = await api.reportTemplate.getAll(null);
			reportRows = response.success ? response.data?.rows || [] : [];
			loadReportKind('phishing');
		} catch (error) {
			console.error('Failed to load report template:', error);
			reportTemplateError = 'Failed to load template';
		} finally {
			hideIsLoading();
			isReportTemplateModalVisible = true;
		}
	};

	// unsaved editor content per kind, kept while the modal is open so
	// switching kind does not lose edits
	let reportDrafts = {};

	// switches the editor to another kind, keeping the edits of the current one
	const selectReportKind = (kind) => {
		if (kind === reportKind) return;
		reportDrafts[reportKind] = reportTemplateContent;
		loadReportKind(kind);
	};

	// loads the kind's unsaved edits, or its stored template, into the editor
	const loadReportKind = (kind) => {
		reportKind = kind;
		reportTemplateError = '';
		const row = reportRows.find((r) => reportRowKind(r) === kind);
		reportTemplateContent = reportDrafts[kind] ?? (row?.content || '');
		reportTemplateID = row?.id || null;
		reportEditor?.replaceContent(reportTemplateContent);
	};

	// replaces the editor content with the built in default for the selected
	// kind. nothing is stored until the user saves
	const onConfirmUseDefault = async () => {
		const response = await api.reportTemplate.getDefault(reportApiKind(reportKind));
		if (response.success) {
			reportTemplateContent = response.data?.content || '';
			reportEditor?.replaceContent(reportTemplateContent, true);
			addToast('Default loaded, click Save to keep it', 'Info');
		}
		return response;
	};

	// re-fetch the templates after a save so the active kind keeps its id
	const refreshReportRows = async () => {
		const response = await api.reportTemplate.getAll(null);
		reportRows = response.success ? response.data?.rows || [] : [];
		const row = reportRows.find((r) => reportRowKind(r) === reportKind);
		if (row?.id) {
			reportTemplateID = row.id;
		}
	};

	const closeReportTemplateModal = () => {
		isReportTemplateModalVisible = false;
		reportTemplateError = '';
	};

	const onSubmitReportTemplate = async (event) => {
		const saveOnly = event?.saveOnly || false;
		isReportTemplateSubmitting = true;
		reportTemplateError = '';
		try {
			let response;
			if (reportTemplateID) {
				response = await api.reportTemplate.update(reportTemplateID, {
					content: reportTemplateContent
				});
			} else {
				response = await api.reportTemplate.create({
					content: reportTemplateContent,
					isTraining: reportKind === 'training',
					isProgram: reportKind === 'program'
				});
				if (response.success && response.data?.id) {
					reportTemplateID = response.data.id;
				}
			}
			if (response.success) {
				await refreshReportRows();
				addToast('Report template saved', 'Success');
				if (!saveOnly) {
					isReportTemplateModalVisible = false;
				}
			} else {
				reportTemplateError = response.error || 'Failed to save template';
			}
		} catch (error) {
			console.error('Failed to save report template:', error);
			reportTemplateError = 'Failed to save template';
		} finally {
			isReportTemplateSubmitting = false;
		}
	};

	// texts leave out programs in the modes that hide them
	let showPrograms = $derived(showsSimulation($displayMode));
</script>

{#if loaded}
<div class="flex flex-wrap gap-6">
	<SettingsCard title="PDF Reports" description="Generate PDF reports for {showPrograms ? 'campaigns and programs' : 'campaigns'}. Requires Chromium and system dependencies.">
		<div class="mt-2 space-y-4">
			<div class="text-sm flex items-center gap-2">
				<span class="text-gray-500 dark:text-gray-400">Status</span>
				<StatusBadge tone={isReportPDFEnabled ? 'success' : 'neutral'}>
					{isReportPDFEnabled ? 'Enabled' : 'Disabled'}
				</StatusBadge>
			</div>
		</div>
		{#snippet footer()}
			<Button
				size={'large'}
				variant={isReportPDFEnabled ? 'danger-outline' : 'primary'}
				disabled={isTogglingReportPDF}
				onclick={onClickReportPDFToggle}
			>
				{isReportPDFEnabled ? 'Disable' : 'Enable'}
			</Button>
		{/snippet}
	</SettingsCard>

	{#if isReportPDFEnabled}
		<SettingsCard title="Report Template" description="Default HTML templates used when generating {showPrograms ? 'campaign and program' : 'campaign'} PDF reports. Companies without their own template fall back to these.">
			{#snippet footer()}
				<Button size={'large'} onclick={openReportTemplateModal}>Edit Template</Button>
			{/snippet}
		</SettingsCard>

		<SettingsCard title="Report Delivery" description="Default delivery settings used to email {showPrograms ? 'campaign and program' : 'campaign'} reports. Companies without their own configuration fall back to this.">
			{#if hasReportDeliveryDefaults !== null}
				<div class="mt-2 space-y-4">
					<div class="text-sm flex items-center gap-2">
						<span class="text-gray-500 dark:text-gray-400">Defaults</span>
						<StatusBadge tone={hasReportDeliveryDefaults ? 'success' : 'neutral'}>
							{hasReportDeliveryDefaults ? 'Configured' : 'Not configured'}
						</StatusBadge>
					</div>
				</div>
			{/if}
			{#snippet footer()}
				<Button size={'large'} onclick={() => (isReportDeliveryModalVisible = true)}
					>Configure</Button
				>
			{/snippet}
		</SettingsCard>

		<SettingsCard title="Report Screenshots" description="Screenshots of emails and pages in reports are taken once the page has loaded. A page that shows its content later can be given more time.">
			<Form onsubmit={onSaveScreenshotWait} fullWidth>
				<TextField
					required
					width="full"
					type="number"
					min={0}
					max={10}
					bind:value={screenshotWait}
					toolTipText="Extra seconds each page screenshot waits after the page has loaded, 0 to 10. A page can also set the data-report-ready attribute on an element when it is ready, and the screenshot waits for it."
					>Page wait (seconds)</TextField
				>
				<FormError message={screenshotWaitError} />
				<div class="mt-6 flex justify-end">
					<FormButton size={'large'}>Save Changes</FormButton>
				</div>
			</Form>
		</SettingsCard>
	{/if}
</div>
{/if}

<CompanyReportDeliveryModal bind:visible={isReportDeliveryModalVisible} isGlobal={true} />

{#if isReportTemplateModalVisible}
	<Modal
		bind:visible={isReportTemplateModalVisible}
		headerText="Edit Report Template"
		onClose={closeReportTemplateModal}
	>
		{#if reportTemplateID}
			<InstalledResourceBadge
				resourceType="reporttemplate"
				resourceId={reportTemplateID}
				variant="notice"
			/>
		{/if}
		<FormGrid
			onsubmit={onSubmitReportTemplate}
			isSubmitting={isReportTemplateSubmitting}
			modalMode="update"
		>
			<div
				class="w-80vw max-w-full col-start-1 col-end-4 row-start-1 py-8 px-6 flex flex-col bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 transition-colors duration-200"
			>
				<div class="flex flex-wrap items-center gap-2 mb-4">
					<span class="text-sm font-semibold text-gray-600 dark:text-gray-300">Report for</span>
					<div
						class="flex items-center rounded overflow-hidden border border-gray-300 dark:border-gray-600 text-sm"
					>
						<button
							type="button"
							class="px-3 py-1 transition-colors duration-200 {reportKind === 'phishing'
								? 'bg-cta-blue text-white'
								: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-700'}"
							onclick={() => selectReportKind('phishing')}
						>
							Phishing
						</button>
						<button
							type="button"
							class="px-3 py-1 transition-colors duration-200 {reportKind === 'training'
								? 'bg-training-completed text-white'
								: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-700'}"
							onclick={() => selectReportKind('training')}
						>
							Training
						</button>
						<ConditionalDisplay show="simulation">
							<button
								type="button"
								class="px-3 py-1 transition-colors duration-200 {reportKind === 'program'
									? 'bg-cta-blue text-white'
									: 'text-gray-700 dark:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-700'}"
								onclick={() => selectReportKind('program')}
							>
								Program
							</button>
						</ConditionalDisplay>
					</div>
					<div class="ml-auto flex flex-wrap items-center justify-end gap-2">
						<ReportPreviewPDF content={reportTemplateContent} kind={reportApiKind(reportKind)} />
						<ActionButton
							variant="secondary"
							icon="reset"
							onclick={() => (isUseDefaultAlertVisible = true)}
						>
							Use Latest Default
						</ActionButton>
					</div>
				</div>
				<!-- each report kind has its own sample data, and the program report its
				own variables, which the editor reads on mount -->
				{#key reportKind}
					<Editor
						bind:this={reportEditor}
						contentType="report"
						bind:value={reportTemplateContent}
						reportSample={reportKind === 'program' ? programReportSampleData : null}
						reportVariables={reportKind === 'program' ? programReportCategories : null}
						reportTraining={reportKind === 'training'}
					/>
				{/key}
				<FormError message={reportTemplateError} />
			</div>
			<FormFooter isSubmitting={isReportTemplateSubmitting} closeModal={closeReportTemplateModal} />
		</FormGrid>
	</Modal>
{/if}

{#if isUseDefaultAlertVisible}
	<Alert
		headline="Use Latest Default"
		bind:visible={isUseDefaultAlertVisible}
		onConfirm={onConfirmUseDefault}
		ok="Replace"
	>
		<div class="mt-4 text-gray-700 dark:text-gray-200 space-y-3">
			<p>
				Replace the {reportKind} report template in the editor with the latest built in default?
			</p>
			<p>Nothing is saved until you click Save. Cancel keeps the stored template.</p>
		</div>
	</Alert>
{/if}

{#if isReportPDFEnableModalVisible}
	<Alert
		headline="Enable PDF Reports"
		bind:visible={isReportPDFEnableModalVisible}
		onConfirm={onConfirmEnableReportPDF}
		ok="Enable"
	>
		<div class="mt-4 text-gray-700 dark:text-gray-200 space-y-3">
			<p>
				PDF report generation requires Chromium and additional system dependencies that are not part
				of the standard installation.
			</p>
			<p>
				Before enabling, ensure the host has the required libraries and any AppArmor restrictions on
				unprivileged user namespaces have been addressed.
			</p>
			<p>
				See <a
					href="https://phishing.club/guide/settings/#pdf-reports"
					target="_blank"
					rel="noopener noreferrer"
					class="underline">the setup guide</a
				> for dependency installation and AppArmor configuration.
			</p>
		</div>
	</Alert>
{/if}
