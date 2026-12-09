<script>
	// The campaigns or programs of the company in tabs by state: active,
	// completed and, when the policy shows it, upcoming. The tab is kept in the
	// tab query parameter, the paging in the table parameters.
	import { onMount, onDestroy, untrack } from 'svelte';
	import { page } from '$app/stores';
	import { replaceState } from '$app/navigation';
	import TabBar from '$lib/components/TabBar.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import PortalNameCell from '$lib/components/portal/PortalNameCell.svelte';
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import Tag from '$lib/components/Tag.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalSession } from '$lib/portal/session.js';
	import Note from '$lib/components/Note.svelte';
	import {
		stateBadge,
		formatShortDateTime,
		formatCount,
		percent,
		pageQuery,
		TURNED_OFF_TEXT
	} from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	/**
	 * kind is campaigns or programs
	 * @type {{ kind?: string, load: (state: string, query: any) => Promise<any> }}
	 */
	let { kind = 'campaigns', load } = $props();

	// the kind is fixed for the life of the component
	const isCampaign = untrack(() => kind) === 'campaigns';
	const startKey = isCampaign ? 'sendStartAt' : 'startAt';
	const endKey = isCampaign ? 'sendEndAt' : 'endAt';
	const sortColumns = isCampaign
		? { name: 'name', start: 'send_start_at', end: 'send_end_at', closed: 'closed_at' }
		: { name: 'name', start: 'start_at', end: 'end_at', closed: 'closed_at' };

	let showUpcoming = $derived($portalSession.policy.showUpcoming);
	let tabs = $derived([
		{ id: 'active', label: 'Active' },
		...(showUpcoming ? [{ id: 'upcoming', label: 'Upcoming' }] : []),
		{ id: 'completed', label: 'Completed' }
	]);

	const wanted = $page.url.searchParams.get('tab');
	let tab = $state(
		wanted === 'completed' || (wanted === 'upcoming' && $portalSession.policy.showUpcoming)
			? wanted
			: 'active'
	);

	const tableParams = newTableURLParams({ sortBy: 'start', sortOrder: 'desc' });
	let rows = $state([]);
	let hasNextPage = $state(false);
	let isLoading = $state(false);
	// the server turned this tab off (403), for example upcoming after a policy change
	let turnedOff = $state(false);
	let seq = 0;

	const refresh = async () => {
		const id = ++seq;
		isLoading = true;
		try {
			const res = await load(tab, pageQuery(tableParams, sortColumns));
			if (id !== seq) return;
			turnedOff = res.statusCode === 403;
			if (!res.success) {
				if (res.statusCode !== 401 && !turnedOff) addToast(`Failed to load the ${kind}`, 'Error');
				rows = [];
				hasNextPage = false;
				return;
			}
			rows = res.data?.rows ?? [];
			hasNextPage = !!res.data?.hasNextPage;
		} catch (e) {
			console.error(`failed to load the ${kind}`, e);
			if (id === seq) addToast(`Failed to load the ${kind}`, 'Error');
		} finally {
			if (id === seq) isLoading = false;
		}
	};

	const selectTab = (id) => {
		if (id === tab) return;
		tab = id;
		const url = new URL(window.location.href);
		url.searchParams.set('tab', id);
		replaceState(url, {});
		rows = [];
		// back to the first page, which loads the new tab
		tableParams.currentPage = 1;
	};

	// a tab the policy no longer shows, such as upcoming, falls back to the first
	let mounted = $state(false);
	$effect(() => {
		if (mounted && !tabs.some((t) => t.id === tab)) untrack(() => selectTab(tabs[0].id));
	});

	onMount(() => {
		mounted = true;
		tableParams.onChange(refresh);
		refresh();
	});
	onDestroy(() => tableParams.unsubscribe());

	// a rate of the list totals as a cell: the percent, and the counts on
	// hover. A withheld or missing count shows a dash
	const rate = (part, base) => {
		const p = percent(part, base);
		return p == null ? { text: '', title: '' } : { text: `${p}%`, title: `${formatCount(part)} of ${formatCount(base)}` };
	};
	const clickedOf = (row) => rate(row.totals?.clicked, row.totals?.sent);
	const reportedOf = (row) => rate(row.totals?.reported, row.totals?.sent);
	const trainedOf = (row) => rate(row.totals?.trainingCompleted, row.totals?.trainingSent);

	// the training column shows only when a row of the page has training. It
	// costs the Start column below 2xl so the table fits at 1280 px
	let showTraining = $derived(rows.some((row) => row.totals?.trainingSent != null));
	let endLabel = $derived(tab === 'completed' ? 'Closed' : 'End');
	let columns = $derived([
		{ column: 'Name', size: 'large', compact: true },
		{ column: 'Status', size: 'small', compact: true },
		{ column: 'Start', size: 'medium', hideBelow: showTraining ? '2xl' : 'md' },
		{ column: endLabel, size: 'medium', hideBelow: 'md' },
		{ column: 'Recipients', size: 'small', alignText: 'right', hideBelow: 'sm' },
		{ column: 'Clicked', size: 'small', alignText: 'right', hideBelow: 'lg' },
		{ column: 'Reported', size: 'small', alignText: 'right', hideBelow: 'lg' },
		...(showTraining
			? [{ column: 'Training completed', size: 'medium', alignText: 'right', hideBelow: 'lg' }]
			: [])
	]);
	let sortable = $derived(['Name', 'Start', endLabel]);
	let base = $derived(isCampaign ? '/campaigns' : '/programs');
</script>

<TabBar items={tabs} active={tab} label={isCampaign ? 'Campaign states' : 'Program states'} onselect={(id) => selectTab(id)} />

<div class="mt-4">
	{#if turnedOff}
		<Note boxed>{TURNED_OFF_TEXT}</Note>
	{:else}
	<Table
		{columns}
		{sortable}
		hasData={rows.length > 0}
		plural={kind}
		pagination={tableParams}
		hasActions={false}
		isGhost={isLoading}
		{hasNextPage}
	>
		{#each rows as row (row.id)}
			<TableRow>
				<PortalNameCell href={`${base}/${row.id}/`} name={row.name}>
					{#if row.isAnonymous}<Tag title="Results are shown without names">Anonymous</Tag>{/if}
					{#if row.isTraining}<Tag>Training</Tag>{/if}
					{#if row.isTest}<Tag>Test</Tag>{/if}
				</PortalNameCell>
				<td class="pl-4 pr-4 whitespace-nowrap">
					<StatusBadge tone={stateBadge(row.state).tone}>{stateBadge(row.state).label}</StatusBadge>
				</td>
				<TableCell value={formatShortDateTime(row[startKey])} hideBelow={showTraining ? '2xl' : 'md'} />
				<TableCell
					value={formatShortDateTime(tab === 'completed' ? row.closedAt : row[endKey])}
					hideBelow="md"
				/>
				<TableCell value={formatCount(row.recipientCount)} alignText="right" hideBelow="sm" />
				{#each showTraining ? [clickedOf(row), reportedOf(row), trainedOf(row)] : [clickedOf(row), reportedOf(row)] as cell}
					{#if cell.text}
						<TableCell alignText="right" hideBelow="lg"><span title={cell.title}>{cell.text}</span></TableCell>
					{:else}
						<TableCell alignText="right" hideBelow="lg" />
					{/if}
				{/each}
			</TableRow>
		{/each}
	</Table>
	{/if}
</div>
