<script>
	import { onMount, onDestroy } from 'svelte';
	import { page } from '$app/stores';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import StatTiles from '$lib/components/StatTiles.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import Note from '$lib/components/Note.svelte';
	import ToolTip from '$lib/components/ToolTip.svelte';
	import Button from '$lib/components/Button.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import TableCellAction from '$lib/components/table/TableCellAction.svelte';
	import TableCellEmpty from '$lib/components/table/TableCellEmpty.svelte';
	import ProgramTrendChart from '$lib/components/program/ProgramTrendChart.svelte';
	import PortalProgramTimeline from '$lib/components/portal/PortalProgramTimeline.svelte';
	import PortalScheduleModal from '$lib/components/portal/PortalScheduleModal.svelte';
	import PortalAllowListingModal from '$lib/components/portal/PortalAllowListingModal.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import PortalGroupResults from '$lib/components/portal/PortalGroupResults.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession, showsGroups, showsNamed } from '$lib/portal/session.js';
	import {
		stateBadge,
		formatDateTime,
		formatCount,
		pageQuery,
		isNotFound,
		isTurnedOff,
		TURNED_OFF_TEXT,
		ACCENT_BUTTON,
		shareOf
	} from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';
	import { reportResult } from '$lib/portal/report.js';

	const id = $page.params.id;

	let program = $state.raw(null);
	let notFound = $state(false);
	let turnedOff = $state(false);
	let isDownloading = $state(false);
	let scheduleModal;
	let allowListingModal;

	const policy = $derived($portalSession.policy);
	const isAnon = $derived(!!program?.isAnonymous);
	const isAnonymized = $derived(!!program?.isAnonymized);
	const results = $derived(program?.results);
	const summary = $derived(results?.summary);
	const started = $derived(!!program && program.state !== 'upcoming');
	const showGroups = $derived(started && showsGroups(policy));
	const showRecipients = $derived(
		!!recipientParams && started && showsNamed(policy) && !isAnon && !isAnonymized
	);
	const canDownload = $derived(policy.downloadReports && started);
	const months = $derived((results?.months ?? []).filter((m) => m.sent != null));

	const enrollmentText = {
		active: 'Active',
		completed: 'Completed',
		exited: 'Removed',
		stopped: 'Stopped'
	};

	const share = shareOf;
	const tiles = $derived.by(() => {
		const s = summary;
		if (!s) return [];
		const hiddenTip = 'Too few to stay anonymous';
		const list = [
			{ key: 'recipients', title: 'Recipients', value: s.recipients, color: 'text-recipients', icon: 'recipients' }
		];
		if (program.hasPhishing !== false) {
			list.push(
				{ key: 'sent', title: 'Sent', value: s.sent, hiddenTip, color: 'text-message-sent', icon: 'sent' },
				{ key: 'clicked', title: 'Clicked', value: s.clickedLink, hiddenTip, color: 'text-page-visited', icon: 'clicked', percentages: [share(s.clickedLink, s.sent, 'of sent')] },
				{ key: 'submitted', title: 'Submitted', value: s.submittedData, hiddenTip, color: 'text-submitted-data', icon: 'submitted', percentages: [share(s.submittedData, s.sent, 'of sent')] },
				{ key: 'reported', title: 'Reported', value: s.reported, hiddenTip, color: 'text-reported dark:text-slate-300', icon: 'reported', percentages: [share(s.reported, s.sent, 'of sent')] }
			);
		}
		if (program.hasTraining) {
			list.push(
				{ key: 'trainingCompleted', title: 'Training completed', value: s.trainingCompleted, hiddenTip, color: 'text-training-completed', icon: 'training', percentages: [share(s.trainingCompleted, s.trainingSent, 'of training sent')] }
			);
		}
		return list.slice(0, 6);
	});

	// recipients
	let recipientParams = $state.raw(null);
	const recipientSort = { name: 'name', email: 'email', department: 'department', status: 'status' };
	let recipients = $state.raw([]);
	let recipientsNext = $state(false);
	let recipientsLoading = $state(false);
	let recipientsOff = $state(false);
	const loadRecipients = async () => {
		recipientsLoading = true;
		try {
			const res = await portalApi.programs.recipients(id, pageQuery(recipientParams, recipientSort));
			if (res.success) {
				recipients = res.data?.rows ?? [];
				recipientsNext = !!res.data?.hasNextPage;
			} else if (isTurnedOff(res)) {
				recipientsOff = true;
			} else if (res.statusCode !== 401) {
				addToast('Failed to load the recipients', 'Error');
			}
		} finally {
			recipientsLoading = false;
		}
	};

	const loadGroups = async (by) => {
		const res = await portalApi.programs.groups(id, by);
		if (isTurnedOff(res)) return { turnedOff: true };
		if (!res.success || !res.data) return null;
		const rows = res.data.rows ?? [];
		return {
			outcomesHidden: !!res.data.anonymous || rows.some((r) => r.outcomesHidden),
			rows,
			omitted: res.data.omitted ?? 0
		};
	};

	const loadTimeline = (from, to) => portalApi.programs.timeline(id, from, to);

	const download = async () => {
		isDownloading = true;
		try {
			const res = await portalApi.programs.downloadReport(id);
			reportResult(res);
		} finally {
			isDownloading = false;
		}
	};

	onMount(async () => {
		const res = await portalApi.programs.get(id);
		if (!res.success) {
			if (isNotFound(res)) notFound = true;
			else if (isTurnedOff(res)) turnedOff = true;
			else if (res.statusCode !== 401) addToast('Failed to load the program', 'Error');
			return;
		}
		const p = res.data;
		if (p.state !== 'upcoming' && !p.isAnonymous && !p.isAnonymized && showsNamed(policy)) {
			recipientParams = newTableURLParams({ prefix: 'r', sortBy: 'name', sortOrder: 'asc', noScroll: true });
			recipientParams.onChange(loadRecipients);
		}
		program = p;
		if (recipientParams) loadRecipients();
	});
	onDestroy(() => recipientParams?.unsubscribe());
</script>

<PortalHeadTitle title={program?.name || 'Program'} />
<main>
	{#if notFound}
		<PortalNotFound back="/programs/" backLabel="Back to programs" />
	{:else if !policy.viewPrograms || turnedOff}
		<PortalTurnedOff back="/programs/" backLabel="Back to programs" />
	{:else if program}
		<nav class="mb-2 text-sm" aria-label="Breadcrumb">
			<a href="/programs/" class="pc-focus portal-link rounded-sm">Programs</a>
		</nav>
		<div class="flex flex-wrap items-center justify-between gap-x-6 gap-y-3">
			<div class="min-w-0 flex flex-wrap items-center gap-x-3 gap-y-1">
				<Headline preserveCase>{program.name}</Headline>
				<StatusBadge tone={stateBadge(program.state).tone}>{stateBadge(program.state).label}</StatusBadge>
				{#if program.isAnonymous}
					<span class="inline-flex items-center"
						><Tag>Anonymous</Tag><ToolTip
							>Totals only, in whole months, never per person. Numbers too small to stay anonymous are hidden.</ToolTip
						></span
					>
				{:else if program.isAnonymized}
					<span class="inline-flex items-center"
						><Tag>Anonymized</Tag><ToolTip>Totals and group sizes only.</ToolTip></span
					>
				{/if}
			</div>
			{#if policy.allowListing || canDownload}
				<div class="flex flex-wrap gap-2">
					{#if policy.allowListing}
						<Button variant="secondary" size="large" onclick={() => allowListingModal.open(id, program.name)}
							>Allow listing</Button
						>
					{/if}
					{#if canDownload}
						<Button backgroundColor={ACCENT_BUTTON} size="large" disabled={isDownloading} onclick={download}
							>Download report</Button
						>
					{/if}
				</div>
			{/if}
		</div>
		<dl class="mt-2 flex flex-wrap gap-x-8 gap-y-1 text-sm text-slate-700 dark:text-gray-200">
			{#if program.startAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">Start</dt> <dd class="inline">{formatDateTime(program.startAt)}</dd></div>
			{/if}
			{#if program.endAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">End</dt> <dd class="inline">{formatDateTime(program.endAt)}</dd></div>
			{/if}
			{#if program.closedAt}
				<div><dt class="inline text-slate-500 dark:text-gray-400">Closed</dt> <dd class="inline">{formatDateTime(program.closedAt)}</dd></div>
			{/if}
		</dl>

		{#if !started}
			<Note boxed class="mt-4">Not started yet</Note>
		{:else}
			{#if tiles.length}
				<StatTiles {tiles} class="mt-6" />
			{/if}

			{#if months.length}
				<section class="mt-8" data-section="trend">
					<SubHeadline>Monthly results</SubHeadline>
					<div class="mt-4">
						<ProgramTrendChart {months} />
					</div>
				</section>
			{/if}

			{#if !isAnon}
				<section class="mt-8" data-section="timeline">
					<SubHeadline>Timeline</SubHeadline>
					<div class="mt-4">
						<PortalProgramTimeline
							load={loadTimeline}
							timeZone={program.timeZone || ''}
							hasPhishing={program.hasPhishing !== false}
							hasTraining={!!program.hasTraining}
							showPlanned={policy.showUpcoming}
						/>
					</div>
				</section>
			{/if}

			{#if showGroups}
				<section class="mt-8" data-section="groups">
					<PortalGroupResults
						load={loadGroups}
						showTraining={!!program.hasTraining}
						showPhishing={program.hasPhishing !== false}
						totalLabel="Sent"
					/>
				</section>
			{/if}

			{#if showRecipients}
				<section class="mt-2" data-section="recipients">
					<SubHeadline>Recipients</SubHeadline>
					{#if recipientsOff}
						<Note boxed class="mt-4 mb-8">{TURNED_OFF_TEXT}</Note>
					{:else}
					<div class="mt-4">
						<Table
							columns={[
								{ column: 'Name', size: 'medium' },
								{ column: 'Email', size: 'medium', hideBelow: 'md' },
								{ column: 'Department', size: 'medium', hideBelow: '2xl' },
								{ column: 'Status', size: 'small', hideBelow: 'sm' },
								{ column: 'Sent', size: 'small', alignText: 'right', compact: true },
								// a program without phishing has no clicks, submits or reports
								...(program.hasPhishing !== false
									? [
											{ column: 'Clicked', size: 'small', alignText: 'right', compact: true },
											{ column: 'Submitted', size: 'small', alignText: 'right', compact: true },
											{ column: 'Reported', size: 'small', alignText: 'right', compact: true }
										]
									: [])
							]}
							sortable={['Name', 'Email', 'Department', 'Status']}
							hasData={recipients.length > 0}
							plural="recipients"
							pagination={recipientParams}
							hasActions={policy.showUpcoming}
							isGhost={recipientsLoading}
							hasNextPage={recipientsNext}
						>
							{#each recipients as r, i (r.recipientId ?? `row-${i}`)}
								<TableRow>
									{#if r.recipientId && policy.viewRecipients}
										<TableCellLink href={`/recipients/${r.recipientId}/`} title={r.name} wrap>{r.name}</TableCellLink>
									{:else}
										<TableCell value={r.name} wrap />
									{/if}
									<TableCell value={r.email} hideBelow="md" />
									<TableCell value={r.department} hideBelow="2xl" />
									<TableCell value={enrollmentText[r.status] ?? ''} hideBelow="sm" />
									<TableCell value={formatCount(r.sends)} alignText="right" />
									{#if program.hasPhishing !== false}
										<TableCell value={formatCount(r.clicked)} alignText="right" />
										<TableCell value={formatCount(r.submitted)} alignText="right" />
										<TableCell value={formatCount(r.reported)} alignText="right" />
									{/if}
									{#if policy.showUpcoming}
										<TableCellEmpty />
										<TableCellAction>
											{#if r.recipientId && r.status === 'active'}
												<button
													type="button"
													class="pc-focus portal-link rounded-sm text-sm font-semibold"
													onclick={() => scheduleModal.open(id, r.recipientId, r.name)}>Schedule</button
												>
											{/if}
										</TableCellAction>
									{/if}
								</TableRow>
							{/each}
						</Table>
					</div>
					{/if}
				</section>
			{/if}
		{/if}
	{/if}
</main>
<PortalScheduleModal bind:this={scheduleModal} />
<PortalAllowListingModal kind="program" bind:this={allowListingModal} />
