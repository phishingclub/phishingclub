<script>
	// Results grouped by department, position or language, with a picker.
	// rows: [{ group, total, clicked, submitted, reported, trainingStarted,
	// trainingCompleted, suppressed }]. A null outcome is withheld.
	import { onMount, onDestroy } from 'svelte';
	import SubHeadline from '$lib/components/SubHeadline.svelte';
	import Note from '$lib/components/Note.svelte';
	import ToolTip from '$lib/components/ToolTip.svelte';
	import Table from '$lib/components/table/Table.svelte';
	import TableRow from '$lib/components/table/TableRow.svelte';
	import TableCell from '$lib/components/table/TableCell.svelte';
	import { formatCount, percent, TURNED_OFF_TEXT } from '$lib/portal/format.js';

	// load answers null on failure and { turnedOff: true } when the policy turned the view off
	/** @type {(by: string) => Promise<{ outcomesHidden?: boolean, rows?: any[], omitted?: number, turnedOff?: boolean } | null>} */
	let {
		load,
		isTraining = false,
		showTraining = false,
		showPhishing = true,
		/** the column name of the group size */
		totalLabel = 'Recipients'
	} = $props();

	const OPTIONS = [
		{ value: 'department', label: 'Department' },
		{ value: 'position', label: 'Position' },
		{ value: 'language', label: 'Language' }
	];

	let by = $state('department');
	let result = $state.raw(null);
	let isLoading = $state(true);
	let failed = $state(false);
	let seq = 0;

	const refresh = async () => {
		const id = ++seq;
		isLoading = true;
		failed = false;
		try {
			const r = await load(by);
			if (id !== seq) return;
			result = r;
			failed = !r;
		} finally {
			if (id === seq) isLoading = false;
		}
	};

	// a phone names the group column Group, the picker above says by what,
	// and Training completed only Completed
	let isPhone = $state(false);
	let phoneQuery = null;
	const onPhoneChange = () => (isPhone = !!phoneQuery?.matches);
	onMount(() => {
		phoneQuery = window.matchMedia('(max-width: 639px)');
		onPhoneChange();
		phoneQuery.addEventListener('change', onPhoneChange);
		refresh();
	});
	onDestroy(() => phoneQuery?.removeEventListener('change', onPhoneChange));

	const phishing = $derived(showPhishing && !isTraining);
	const training = $derived(showTraining || isTraining);
	const hidden = $derived(!!result?.outcomesHidden);
	const groupLabel = $derived(
		isPhone ? 'Group' : (OPTIONS.find((o) => o.value === by)?.label ?? 'Group')
	);
	// a phone shows the group, its size and one outcome, Clicked or else
	// Training completed, so the table fits without sideways scroll
	const completedHideBelow = $derived(phishing ? 'sm' : '');
	const columns = $derived([
		{ column: groupLabel, size: 'medium', compact: true },
		{ column: totalLabel, size: 'small', alignText: 'right', compact: true },
		...(!hidden && phishing
			? [
					{ column: 'Clicked', size: 'small', alignText: 'right', compact: true },
					{ column: 'Submitted', size: 'small', alignText: 'right', compact: true, hideBelow: 'sm' }
				]
			: []),
		...(!hidden && training
			? [
					{ column: 'Training started', size: 'small', alignText: 'right', compact: true, hideBelow: 'sm' },
					{ column: isPhone ? 'Completed' : 'Training completed', size: 'small', alignText: 'right', compact: true, hideBelow: completedHideBelow }
				]
			: []),
		...(!hidden && phishing
			? [{ column: 'Reported', size: 'small', alignText: 'right', compact: true, hideBelow: 'sm' }]
			: [])
	]);

	const cell = (value, total) => {
		if (value == null) return 'Hidden';
		const p = percent(value, total);
		return p == null ? formatCount(value) : `${formatCount(value)} (${p}%)`;
	};
	// the group size: a program without phishing counts its training sends,
	// as the admin program page names them Sent
	const totalOf = (row) => row.total ?? (phishing ? row.sent : row.trainingSent);
	const rows = $derived(result?.rows ?? []);
	const turnedOff = $derived(!!result?.turnedOff);
	// a merged row of small groups, or a row whose outcomes are withheld
	const hasMerged = $derived(rows.some((r) => r.suppressed || r.key === 'other'));
	const hasWithheld = $derived(
		!hidden &&
			rows.some(
				(r) =>
					[r.clicked, r.submitted, r.reported, r.trainingStarted, r.trainingCompleted].some(
						(v) => v === null
					) &&
					(r.suppressed || r.key === 'other')
			)
	);
</script>

<div class="flex flex-wrap items-center justify-between gap-3">
	<SubHeadline>Results by group</SubHeadline>
	<label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300" class:hidden={turnedOff}>
		Group by
		<select bind:value={by} onchange={refresh} class="pc-select pc-focus h-8 text-sm">
			{#each OPTIONS as option (option.value)}
				<option value={option.value}>{option.label}</option>
			{/each}
		</select>
	</label>
</div>
{#if turnedOff}
	<Note boxed class="mt-4 mb-8">{TURNED_OFF_TEXT}</Note>
{:else}
{#if hidden}
	<Note class="mt-2">Group sizes only</Note>
{/if}
<div class="mt-4">
	<Table
		{columns}
		hasData={rows.length > 0}
		plural="groups"
		hasActions={false}
		isGhost={isLoading}
		hasNextPage={false}
	>
		{#each rows as row, i (i)}
			<TableRow>
				<TableCell value={row.group || row.name || '(none)'} wrap />
				<TableCell
					value={totalOf(row) == null ? 'Hidden' : formatCount(totalOf(row))}
					alignText="right"
				/>
				{#if !hidden && phishing}
					<TableCell value={cell(row.clicked, totalOf(row))} alignText="right" />
					<TableCell value={cell(row.submitted, totalOf(row))} alignText="right" hideBelow="sm" />
				{/if}
				{#if !hidden && training}
					<TableCell value={cell(row.trainingStarted, row.total ?? row.trainingSent)} alignText="right" hideBelow="sm" />
					<TableCell
						value={cell(row.trainingCompleted, row.total ?? row.trainingSent)}
						alignText="right"
						hideBelow={completedHideBelow}
					/>
				{/if}
				{#if !hidden && phishing}
					<TableCell value={cell(row.reported, totalOf(row))} alignText="right" hideBelow="sm" />
				{/if}
			</TableRow>
		{/each}
	</Table>
	{#if failed}
		<Note>Failed to load</Note>
	{:else}
		{#if hasMerged}
			<Note
				>Small groups merged<ToolTip
					>So no one person stands out.{hasWithheld
						? ' A merged row that is still too small hides its outcomes.'
						: ''}</ToolTip
				></Note
			>
		{/if}
		{#if result?.omitted > 0}
			<Note>{formatCount(result.omitted)} more groups not shown</Note>
		{/if}
	{/if}
</div>
{/if}
