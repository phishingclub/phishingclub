<script>
	import { untrack } from 'svelte';
	import ConditionalDisplay from '$lib/components/ConditionalDisplay.svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { addToast } from '$lib/store/toast';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import Modal from '../Modal.svelte';
	import FormGrid from '../FormGrid.svelte';
	import FormFooter from '../FormFooter.svelte';
	import FormError from '../FormError.svelte';
	import Editor from '../editor/Editor.svelte';
	import ReportPreviewPDF from '../ReportPreviewPDF.svelte';
	import {
		programReportSampleData,
		programReportCategories,
		reportRowKind,
		reportApiKind
	} from '$lib/utils/programReportSample.js';

	// external
	/** @type {{ visible?: boolean, company?: { id: string, name: string } | null }} */
	let { visible = $bindable(), company = null } = $props();
	if (visible === undefined) visible = false;

	// local state
	let content = $state('');
	let templateID = $state(null);
	let error = $state('');
	let isSubmitting = $state(false);
	let loadedForCompanyID = null;
	// the phishing, training and program reports are separate templates; edit one at a time
	let rows = [];
	let reportKind = $state('phishing'); // 'phishing' | 'training' | 'program'
	// unsaved editor content per kind, kept while the modal is open so
	// switching kind does not lose edits
	let drafts = {};
	let reportEditor = $state.raw();

	const load = async () => {
		content = '';
		templateID = null;
		error = '';
		rows = [];
		drafts = {};
		try {
			showIsLoading();
			const response = await api.reportTemplate.getAll(company.id);
			rows = response.success ? response.data?.rows || [] : [];
			loadReportKind('phishing');
		} catch (e) {
			console.error('Failed to load company report template:', e);
			error = 'Failed to load template';
		} finally {
			hideIsLoading();
		}
	};

	// switches the editor to another kind, keeping the edits of the current one
	const selectReportKind = (kind) => {
		if (kind === reportKind) return;
		drafts[reportKind] = content;
		loadReportKind(kind);
	};

	// loads the kind's unsaved edits, or its stored template, into the editor
	const loadReportKind = (kind) => {
		reportKind = kind;
		error = '';
		const row = rows.find((r) => reportRowKind(r) === kind);
		content = drafts[kind] ?? (row?.content || '');
		templateID = row?.id || null;
		// the editor does not follow the bound value, so load the text into it
		reportEditor?.replaceContent(content);
	};

	// re-fetch the templates after a save so the active kind keeps its id
	const refreshRows = async () => {
		const response = await api.reportTemplate.getAll(company.id);
		rows = response.success ? response.data?.rows || [] : [];
		const row = rows.find((r) => reportRowKind(r) === reportKind);
		if (row?.id) {
			templateID = row.id;
		}
	};

	const close = () => {
		visible = false;
		error = '';
	};

	const onSubmit = async (event) => {
		const saveOnly = event?.saveOnly || false;
		isSubmitting = true;
		error = '';
		try {
			let response;
			if (templateID) {
				response = await api.reportTemplate.update(templateID, { content });
			} else {
				response = await api.reportTemplate.create({
					content,
					companyID: company.id,
					isTraining: reportKind === 'training',
					isProgram: reportKind === 'program'
				});
				if (response.success && response.data?.id) {
					templateID = response.data.id;
				}
			}
			if (response.success) {
				await refreshRows();
				addToast('Report template saved', 'Success');
				if (!saveOnly) {
					visible = false;
				}
			} else {
				error = response.error || 'Failed to save template';
			}
		} catch (e) {
			console.error('Failed to save company report template:', e);
			error = 'Failed to save template';
		} finally {
			isSubmitting = false;
		}
	};

	const onDelete = async () => {
		if (!templateID) return;
		isSubmitting = true;
		try {
			const response = await api.reportTemplate.delete(templateID);
			if (response.success) {
				addToast('Report template deleted', 'Success');
				rows = rows.filter((r) => r.id !== templateID);
				templateID = null;
				content = '';
				visible = false;
			} else {
				error = response.error || 'Failed to delete template';
			}
		} catch (e) {
			console.error('Failed to delete company report template:', e);
			error = 'Failed to delete template';
		} finally {
			isSubmitting = false;
		}
	};

	// reactive: load the company template when the modal opens
	$effect.pre(() => {
		if (visible && company && loadedForCompanyID !== company.id) {
			loadedForCompanyID = company.id;
			untrack(() => load());
		}
		if (!visible) {
			loadedForCompanyID = null;
		}
	});
</script>

{#if visible}
	<Modal bind:visible headerText="Report template: {company?.name}" onClose={close}>
		<FormGrid onsubmit={onSubmit} {isSubmitting} modalMode="update">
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
					<div class="ml-auto">
						<ReportPreviewPDF {content} kind={reportApiKind(reportKind)} />
					</div>
				</div>
				<!-- each report kind has its own sample data, and the program report its
				own variables, which the editor reads on mount -->
				{#key reportKind}
					<Editor
						bind:this={reportEditor}
						contentType="report"
						bind:value={content}
						reportSample={reportKind === 'program' ? programReportSampleData : null}
						reportVariables={reportKind === 'program' ? programReportCategories : null}
						reportTraining={reportKind === 'training'}
					/>
				{/key}
				<FormError message={error} />
				{#if templateID}
					<div class="mt-4">
						<button
							type="button"
							class="text-sm text-red-600 dark:text-red-400 hover:underline"
							onclick={onDelete}
							disabled={isSubmitting}
						>
							Delete company template (fall back to global)
						</button>
					</div>
				{/if}
			</div>
			<FormFooter {isSubmitting} closeModal={close} />
		</FormGrid>
	</Modal>
{/if}
