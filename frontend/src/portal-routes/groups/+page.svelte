<script>
	import { onMount, onDestroy } from 'svelte';
	import Headline from '$lib/components/portal/PortalHeadline.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import PortalHeadTitle from '$lib/components/portal/PortalHeadTitle.svelte';
	import PortalTurnedOff from '$lib/components/portal/PortalTurnedOff.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { portalApi } from '$lib/api/portalApi.js';
	import { portalSession } from '$lib/portal/session.js';
	import { formatCount, pageQuery } from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	const params = newTableURLParams({ sortBy: 'name', sortOrder: 'asc' });
	let rows = $state.raw([]);
	let hasNextPage = $state(false);
	let isLoading = $state(false);
	let seq = 0;

	const refresh = async () => {
		const mine = ++seq;
		isLoading = true;
		try {
			const res = await portalApi.groups.list(pageQuery(params, { name: 'name' }));
			if (mine !== seq) return;
			if (!res.success) {
				if (res.statusCode !== 401) addToast('Failed to load the groups', 'Error');
				return;
			}
			rows = res.data?.rows ?? [];
			hasNextPage = !!res.data?.hasNextPage;
		} finally {
			if (mine === seq) isLoading = false;
		}
	};

	onMount(() => {
		if (!$portalSession.policy.viewRecipients) return;
		params.onChange(refresh);
		refresh();
	});
	onDestroy(() => params.unsubscribe());
</script>

<PortalHeadTitle title="Groups" />
<main>
	{#if $portalSession.policy.viewRecipients}
		<Headline>Groups</Headline>
		<div class="mt-4">
			<Table
				columns={[
					{ column: 'Name', size: 'large', compact: true },
					{ column: 'Recipients', size: 'small', alignText: 'right' }
				]}
				sortable={['Name']}
				hasData={rows.length > 0}
				plural="groups"
				pagination={params}
				hasActions={false}
				isGhost={isLoading}
				{hasNextPage}
			>
				{#each rows as g (g.id)}
					<TableRow>
						<TableCellLink href={`/groups/${g.id}/`} title={g.name} wrap>{g.name}</TableCellLink>
						<TableCell value={formatCount(g.recipientCount)} alignText="right" />
					</TableRow>
				{/each}
			</Table>
		</div>
	{:else}
		<PortalTurnedOff />
	{/if}
</main>
