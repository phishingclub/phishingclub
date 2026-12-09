<script>
	// A paged list of recipients, used by the recipients page and a group page.
	import { onMount, onDestroy } from 'svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';
	import { newTableURLParams } from '$lib/service/tableURLParams.js';
	import { fullName, pageQuery } from '$lib/portal/format.js';
	import { addToast } from '$lib/store/toast';

	/** @type {{ load: (query: any) => Promise<any> }} */
	let { load } = $props();

	const sortColumns = {
		'first name': 'first_name',
		'last name': 'last_name',
		email: 'email',
		department: 'department',
		position: 'position',
		city: 'city',
		country: 'country'
	};
	const params = newTableURLParams({ sortBy: 'email', sortOrder: 'asc' });
	let rows = $state([]);
	let hasNextPage = $state(false);
	let isLoading = $state(false);
	let seq = 0;

	const refresh = async () => {
		const mine = ++seq;
		isLoading = true;
		try {
			const res = await load(pageQuery(params, sortColumns));
			if (mine !== seq) return;
			if (!res.success) {
				if (res.statusCode !== 401) addToast('Failed to load the recipients', 'Error');
				return;
			}
			rows = res.data?.rows ?? [];
			hasNextPage = !!res.data?.hasNextPage;
		} finally {
			if (mine === seq) isLoading = false;
		}
	};

	onMount(() => {
		params.onChange(refresh);
		refresh();
	});
	onDestroy(() => params.unsubscribe());
</script>

<Table
	columns={[
		{ column: 'First name', size: 'medium', compact: true },
		{ column: 'Last name', size: 'medium', compact: true },
		{ column: 'Email', size: 'large', compact: true },
		{ column: 'Department', size: 'medium', hideBelow: 'md' },
		{ column: 'Position', size: 'medium', hideBelow: 'lg' },
		{ column: 'City', size: 'small', hideBelow: '2xl' },
		{ column: 'Country', size: 'small', hideBelow: '2xl' }
	]}
	sortable={['First name', 'Last name', 'Email', 'Department', 'Position', 'City', 'Country']}
	hasData={rows.length > 0}
	plural="recipients"
	pagination={params}
	hasActions={false}
	isGhost={isLoading}
	{hasNextPage}
>
	{#each rows as r (r.id)}
		<TableRow>
			<TableCellLink href={`/recipients/${r.id}/`} title={fullName(r)}>{r.firstName ?? ''}</TableCellLink>
			<TableCellLink href={`/recipients/${r.id}/`} title={fullName(r)}>{r.lastName ?? ''}</TableCellLink>
			<TableCellLink href={`/recipients/${r.id}/`} title={r.email}>{r.email ?? ''}</TableCellLink>
			<TableCell value={r.department} hideBelow="md" />
			<TableCell value={r.position} hideBelow="lg" />
			<TableCell value={r.city} hideBelow="2xl" />
			<TableCell value={r.country} hideBelow="2xl" />
		</TableRow>
	{/each}
</Table>
