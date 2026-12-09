<script>
	import { onMount, onDestroy } from 'svelte';
	import { page } from '$app/stores';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import PortalNameCell from '$lib/components/portal/PortalNameCell.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalNotFound from '$lib/components/portal/PortalNotFound.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import Note from '$lib/components/Note.svelte';
	import PortalOutcome from '$lib/components/portal/PortalOutcome.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession, showsNamed } from '$lib/portal/session.js';
	import {
		fullName,
		formatShortDateTime,
		pageQuery,
		isNotFound,
		isTurnedOff,
		TURNED_OFF_TEXT
	} from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	const id = $page.params.id;

	let recipient = $state.raw(null);
	let notFound = $state(false);
	let turnedOff = $state(false);

	const policy = $derived($portalSession.policy);
	const fields = $derived(
		recipient
			? [
				['Email', recipient.email],
				['Phone', recipient.phone],
				['Department', recipient.department],
				['Position', recipient.position],
				['City', recipient.city],
				['Country', recipient.country],
				['Miscellaneous', recipient.misc]
			]
			: []
	);

	let historyParams = $state.raw(null);
	let history = $state.raw([]);
	let historyNext = $state(false);
	let historyLoading = $state(false);
	let historyOff = $state(false);
	// without event times the send time is withheld; rows still come newest first
	const showSentAt = $derived(policy.showEventTimes);
	const loadHistory = async () => {
		historyLoading = true;
		try {
			const res = await portalApi.recipients.history(id, pageQuery(historyParams, { sent: 'sent_at' }));
			if (res.success) {
				history = res.data?.rows ?? [];
				historyNext = !!res.data?.hasNextPage;
			} else if (isTurnedOff(res)) {
				historyOff = true;
			} else if (res.statusCode !== 401) {
				addToast('Failed to load the history', 'Error');
			}
		} finally {
			historyLoading = false;
		}
	};

	onMount(async () => {
		const res = await portalApi.recipients.get(id);
		if (!res.success) {
			if (isNotFound(res)) notFound = true;
			else if (isTurnedOff(res)) turnedOff = true;
			else if (res.statusCode !== 401) addToast('Failed to load the recipient', 'Error');
			return;
		}
		if (showsNamed(policy)) {
			historyParams = newTableURLParams({ prefix: 'h', sortBy: 'sent', sortOrder: 'desc', noScroll: true });
			historyParams.onChange(loadHistory);
		}
		recipient = res.data;
		if (historyParams) loadHistory();
	});
	onDestroy(() => historyParams?.unsubscribe());

	const trainingState = (row) =>
		row.trainingCompleted
			? 'Training completed'
			: row.trainingStarted
				? 'Training started'
				: 'Training not started';

	const hrefOf = (row) =>
		row.kind === 'program'
			? policy.viewPrograms
				? `/programs/${row.id}/`
				: ''
			: `/campaigns/${row.id}/`;
</script>

<PortalHeadTitle title={recipient ? fullName(recipient) : 'Recipient'} />
<main>
	{#if notFound}
		<PortalNotFound back="/recipients/" backLabel="Back to recipients" />
	{:else if !policy.viewRecipients || turnedOff}
		<PortalTurnedOff back="/dashboard/" />
	{:else if recipient}
		<nav class="mb-2 text-sm" aria-label="Breadcrumb">
			<a href="/recipients/" class="pc-focus portal-link rounded-sm">Recipients</a>
		</nav>
		<Headline preserveCase>{fullName(recipient)}</Headline>

		<dl class="mt-4 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-x-8 gap-y-3 max-w-4xl text-sm">
			{#each fields as [label, value] (label)}
				<div class="min-w-0">
					<dt class="text-slate-500 dark:text-gray-400">{label}</dt>
					<dd class="truncate text-slate-800 dark:text-gray-100" title={value ?? ''}>
						{#if value}{value}{:else}<span class="text-slate-400 dark:text-gray-500">-</span>{/if}
					</dd>
				</div>
			{/each}
		</dl>

		<section class="mt-8" data-section="groups">
			<SubHeadline>Groups</SubHeadline>
			<div class="mt-3 flex flex-wrap gap-2">
				{#each recipient.groups ?? [] as g (g.id)}
					<a href={`/groups/${g.id}/`} class="pc-focus rounded"><Tag>{g.name}</Tag></a>
				{:else}
					<span class="text-sm text-slate-500 dark:text-gray-400">No groups</span>
				{/each}
			</div>
		</section>

		{#if historyParams}
			<section class="mt-8" data-section="history">
				<SubHeadline>History</SubHeadline>
				{#if historyOff}
					<Note boxed class="mt-4">{TURNED_OFF_TEXT}</Note>
				{:else}
				<div class="mt-4">
					<Table
						columns={[
							{ column: 'Name', size: 'large', compact: true },
							{ column: 'Kind', size: 'small', hideBelow: 'md' },
							...(showSentAt ? [{ column: 'Sent', size: 'medium' }] : []),
							{ column: 'Read', size: 'small', compact: true },
							{ column: 'Clicked', size: 'small', compact: true },
							{ column: 'Submitted', size: 'small', compact: true },
							{ column: 'Reported', size: 'small', compact: true }
						]}
						sortable={showSentAt ? ['Sent'] : []}
						hasData={history.length > 0}
						plural="sends"
						pagination={historyParams}
						noSearch
						hasActions={false}
						isGhost={historyLoading}
						hasNextPage={historyNext}
					>
						{#each history as row, i (`${row.kind}-${row.id}-${i}`)}
							<TableRow>
								<PortalNameCell href={hrefOf(row)} name={row.name}>
									{#if row.isTest}<Tag>Test</Tag>{/if}
									{#if row.isTraining}<Tag>Training</Tag>{/if}
								</PortalNameCell>
								<TableCell value={row.kind === 'program' ? 'Program' : 'Campaign'} hideBelow="md" />
								{#if showSentAt}
									<TableCell value={formatShortDateTime(row.sentAt)} />
								{/if}
								<PortalOutcome done={row.read} />
								{#if row.isTraining}
									<!-- a training row has no phishing outcomes, its training step spans them -->
									<td
										colspan="3"
										class="pc-cell pl-4 pr-4 text-ellipsis whitespace-nowrap overflow-hidden max-w-0 text-slate-600 dark:text-gray-200"
										data-training-state
									>
										{trainingState(row)}
									</td>
								{:else}
									<PortalOutcome done={row.clicked} />
									<PortalOutcome done={row.submitted} />
									<PortalOutcome done={row.reported} />
								{/if}
							</TableRow>
						{/each}
					</Table>
				</div>
				{/if}
			</section>
		{/if}
	{/if}
</main>
