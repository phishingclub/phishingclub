<script>
	import { onMount } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableUpdateButton from '$lib/components/table/TableUpdateButton.svelte';
	import TableDeleteButton from '$lib/components/table/TableDeleteButton2.svelte';
	import FormError from '$lib/components/FormError.svelte';
	import { addToast } from '$lib/store/toast';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import Modal from '$lib/components/Modal.svelte';
	import BigButton from '$lib/components/BigButton.svelte';
	import FormFooter from '$lib/components/FormFooter.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import { showIsLoading, hideIsLoading } from '$lib/store/loading.js';
	import TableDropDownEllipsis from '$lib/components/table/TableDropDownEllipsis.svelte';
	import DeleteAlert from '$lib/components/modal/DeleteAlert.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import TextField from '$lib/components/TextField.svelte';
	import FormGrid from '$lib/components/FormGrid.svelte';
	import FormColumns from '$lib/components/FormColumns.svelte';
	import FormColumn from '$lib/components/FormColumn.svelte';

	// external
	let { companyId } = $props();

	function getStatPercentages(stats) {
		const totalRecipients = stats.totalRecipients || 0;
		const emailsSent = stats.emailsSent || 0;
		const read = stats.trackingPixelLoaded || 0;
		const clicked = stats.websiteVisits || 0;
		const submitted = stats.dataSubmissions || 0;
		const reported = stats.reported || 0;

		function pct(n, d) {
			return d > 0 ? Math.round((n / d) * 100) : 0;
		}

		return {
			sent: {
				count: emailsSent,
				absolute: pct(emailsSent, totalRecipients),
				relative: pct(emailsSent, totalRecipients)
			},
			read: {
				count: read,
				absolute: pct(read, totalRecipients),
				relative: pct(read, emailsSent)
			},
			clicked: {
				count: clicked,
				absolute: pct(clicked, totalRecipients),
				relative: pct(clicked, read)
			},
			submitted: {
				count: submitted,
				absolute: pct(submitted, totalRecipients),
				relative: pct(submitted, clicked)
			},
			reported: {
				count: reported,
				absolute: pct(reported, totalRecipients),
				relative: pct(reported, emailsSent)
			}
		};
	}

	// bindings
	let form = $state.raw(null);
	const formValues = $state({
		id: null,
		campaignName: '',
		totalRecipients: '',
		emailsSent: '',
		trackingPixelLoaded: '',
		websiteVisits: '',
		dataSubmissions: '',
		reported: '',
		date: ''
	});

	// data
	let modalError = $state('');
	let customStats = $state.raw([]);

	let isModalVisible = $state(false);
	let isSubmitting = $state(false);
	let isTableLoading = $state(true);
	let modalMode = $state(null);
	let modalText = $derived(modalMode === 'create' ? 'New Custom Stats' : 'Update Custom Stats');

	let isDeleteAlertVisible = $state(false);
	let deleteValues = $state({
		id: null,
		name: null
	});

	onMount(() => {
		refreshCustomStats();
	});

	const refreshCustomStats = async () => {
		try {
			isTableLoading = true;
			customStats = await getCustomStats();
		} catch (e) {
			addToast('Failed to get custom stats', 'Error');
			console.error('failed to get custom stats', e);
		} finally {
			isTableLoading = false;
		}
	};

	const getCustomStats = async () => {
		try {
			const res = await api.campaign.getManualCampaignStats(companyId);
			if (res.success) {
				return res.data.rows;
			}
			throw new res.error();
		} catch (e) {
			addToast('Failed to get custom stats', 'Error');
			console.error('failed to get custom stats', e);
		}
		return [];
	};

	const getStatsById = (id) => {
		return customStats.find((s) => s.id === id);
	};

	const onSubmit = async () => {
		try {
			isSubmitting = true;
			if (modalMode === 'create') {
				await create();
			} else {
				await update();
			}
		} finally {
			isSubmitting = false;
		}
	};

	const buildPayload = () => {
		const campaignDate = formValues.date ? new Date(formValues.date).toISOString() : null;
		return {
			campaignName: formValues.campaignName,
			totalRecipients: parseInt(formValues.totalRecipients) || 0,
			emailsSent: parseInt(formValues.emailsSent) || 0,
			trackingPixelLoaded: parseInt(formValues.trackingPixelLoaded) || 0,
			websiteVisits: parseInt(formValues.websiteVisits) || 0,
			dataSubmissions: parseInt(formValues.dataSubmissions) || 0,
			reported: parseInt(formValues.reported) || 0,
			campaignType: 'Scheduled',
			templateName: '',
			companyId: companyId,
			campaignStartDate: campaignDate,
			campaignEndDate: campaignDate,
			campaignClosedAt: campaignDate
		};
	};

	const create = async () => {
		modalError = '';
		try {
			const res = await api.campaign.createStats(buildPayload());
			if (!res.success) {
				modalError = res.error;
				return;
			}
			addToast('Custom stats created', 'Success');
			closeModal();
		} catch (e) {
			addToast('Failed to create custom stats', 'Error');
			console.error('failed to create custom stats:', e);
		}
		refreshCustomStats();
	};

	const update = async () => {
		modalError = '';
		try {
			const res = await api.campaign.updateStats(formValues.id, buildPayload());
			if (!res.success) {
				modalError = res.error;
				return;
			}
			addToast('Custom stats updated', 'Success');
			closeModal();
		} catch (e) {
			addToast('Failed to update custom stats', 'Error');
			console.error('failed to update custom stats', e);
		}
		refreshCustomStats();
	};

	const openDeleteAlert = (stats) => {
		isDeleteAlertVisible = true;
		deleteValues.id = stats.id;
		deleteValues.name = stats.campaignName;
	};

	const onClickDelete = async (id) => {
		const action = api.campaign.deleteStats(id);
		action
			.then((res) => {
				if (!res.success) {
					throw res.error;
				}
				refreshCustomStats();
			})
			.catch((e) => {
				console.error('failed to delete custom stats:', e);
			});
		return action;
	};

	const openCreateModal = () => {
		modalMode = 'create';
		modalError = '';
		resetFormValues();
		isModalVisible = true;
	};

	const openUpdateModal = (id) => {
		modalMode = 'update';
		try {
			showIsLoading();
			const stats = getStatsById(id);
			if (stats) {
				formValues.id = stats.id;
				formValues.campaignName = stats.campaignName;
				formValues.totalRecipients = stats.totalRecipients.toString();
				formValues.emailsSent = stats.emailsSent.toString();
				formValues.trackingPixelLoaded = stats.trackingPixelLoaded.toString();
				formValues.websiteVisits = stats.websiteVisits.toString();
				formValues.dataSubmissions = stats.dataSubmissions.toString();
				formValues.reported = stats.reported.toString();
				formValues.date = stats.campaignStartDate
					? new Date(stats.campaignStartDate).toISOString().slice(0, 16)
					: '';
				isModalVisible = true;
			}
		} catch (e) {
			addToast('Failed to get stats', 'Error');
			console.error('failed to get stats', e);
		} finally {
			hideIsLoading();
		}
	};

	const closeModal = () => {
		modalError = '';
		isModalVisible = false;
		resetFormValues();
		if (form) form.reset();
	};

	const resetFormValues = () => {
		formValues.id = null;
		formValues.campaignName = '';
		formValues.totalRecipients = '';
		formValues.emailsSent = '';
		formValues.trackingPixelLoaded = '';
		formValues.websiteVisits = '';
		formValues.dataSubmissions = '';
		formValues.reported = '';
		formValues.date = '';
	};
</script>

<p class="text-gray-600 dark:text-gray-300 text-sm mb-2">
	Manually recorded campaign results for reporting on activity run outside the platform.
</p>
<!-- no table toolbar here, so pull the table up to a normal gap under the button -->
<div class="flex -mb-8">
	<BigButton onclick={openCreateModal}>Add custom stats</BigButton>
</div>

<Table
	columns={[
		{ column: 'Campaign name', size: 'large' },
		{ column: 'Sent', size: 'small', alignText: 'center' },
		{ column: 'Read', size: 'small', alignText: 'center' },
		{ column: 'Clicked', size: 'small', alignText: 'center' },
		{ column: 'Submitted', size: 'small', alignText: 'center' },
		{ column: 'Reported', size: 'small', alignText: 'center' },
		{ column: 'Started', size: 'small', alignText: 'center' }
	]}
	sortable={[]}
	hasData={!!customStats.length}
	plural="custom statistics"
	isGhost={isTableLoading}
>
	{#each customStats as stats}
		{@const pct = getStatPercentages(stats)}
		<TableRow>
			<TableCell>
				<button
					onclick={() => openUpdateModal(stats.id)}
					class="block w-full py-1 text-left font-medium text-gray-900 dark:text-gray-100"
				>
					{stats.campaignName}
				</button>
			</TableCell>
			<TableCell alignText="center" value={pct.sent.count} />
			<TableCell alignText="center" value={`${pct.read.count} (${pct.read.absolute}%)`} />
			<TableCell
				alignText="center"
				value={`${pct.clicked.count} (${pct.clicked.absolute}%, rel: ${pct.clicked.relative}%)`}
			/>
			<TableCell
				alignText="center"
				value={`${pct.submitted.count} (${pct.submitted.absolute}%, rel: ${pct.submitted.relative}%)`}
			/>
			<TableCell
				alignText="center"
				value={`${pct.reported.count} (${pct.reported.absolute}%, rel: ${pct.reported.relative}%)`}
			/>
			<TableCell alignText="center" value={stats.campaignStartDate} isDate isRelative />
			<TableCellEmpty />
			<TableCellAction>
				<TableDropDownEllipsis>
					<TableUpdateButton onclick={() => openUpdateModal(stats.id)} />
					<TableDeleteButton onclick={() => openDeleteAlert(stats)} />
				</TableDropDownEllipsis>
			</TableCellAction>
		</TableRow>
	{/each}
</Table>

<Modal headerText={modalText} visible={isModalVisible} onClose={closeModal} {isSubmitting}>
	<FormGrid onsubmit={onSubmit} bind:bindTo={form} {isSubmitting} {modalMode}>
		<FormColumns>
			<FormColumn>
				<TextField
					minLength={1}
					maxLength={64}
					required
					bind:value={formValues.campaignName}
					placeholder="Q1 awareness test">Campaign name</TextField
				>
				<TextField
					type="number"
					min="0"
					required
					bind:value={formValues.totalRecipients}
					placeholder="0">Total recipients</TextField
				>

				<TextField type="number" min="0" bind:value={formValues.emailsSent} placeholder="0"
					>Emails sent</TextField
				>
				<TextField type="number" min="0" bind:value={formValues.trackingPixelLoaded} placeholder="0"
					>Emails read</TextField
				>
			</FormColumn>
			<FormColumn>
				<TextField type="number" min="0" bind:value={formValues.websiteVisits} placeholder="0"
					>Links clicked</TextField
				>
				<TextField type="number" min="0" bind:value={formValues.dataSubmissions} placeholder="0"
					>Data submissions</TextField
				>

				<TextField type="number" min="0" bind:value={formValues.reported} placeholder="0"
					>Reported as phishing</TextField
				>
				<TextField type="datetime-local" required bind:value={formValues.date}>Date</TextField>
			</FormColumn>
		</FormColumns>

		<FormError message={modalError} />
		<FormFooter {closeModal} {isSubmitting} />
	</FormGrid>
</Modal>

<DeleteAlert
	list={['All statistics data will be permanently removed']}
	name={deleteValues.name}
	onClick={() => onClickDelete(deleteValues.id)}
	bind:isVisible={isDeleteAlertVisible}
/>
