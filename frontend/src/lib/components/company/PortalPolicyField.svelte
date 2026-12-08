<script>
	import SelectSquare from '$lib/components/SelectSquare.svelte';
	import Note from '$lib/components/Note.svelte';

	// one portal policy field. The choice the level above gives is marked
	// Default and is selected while this level sets nothing. Picking it clears
	// this level's value, picking another sets it.
	export let label = '';
	export let toolTipText = '';
	export let options = [];
	// this level's own value, null when it follows the default
	export let value = null;
	// the value the default gives
	export let inherited = null;
	export let disabled = false;
	// a dependent field whose parent is off: shown as lockedValue, not editable
	export let locked = false;
	export let lockedValue = false;
	export let lockText = '';
	export let id = undefined;
	// width of the choice squares, as SelectSquare takes it
	export let width = 'medium';

	$: choices = options.map((o) => ({
		...o,
		id: id ? `${id}-${String(o.value)}` : undefined,
		note: o.value === inherited ? 'Default' : undefined
	}));

	let choice = null;
	$: choice = locked ? lockedValue : (value ?? inherited);
</script>

<div {id}>
	<SelectSquare
		{label}
		{toolTipText}
		options={choices}
		{width}
		disabled={disabled || locked}
		bind:value={choice}
		onChange={() => (value = choice === inherited ? null : choice)}
	/>
	{#if locked}
		<Note class="mb-2">{lockText}</Note>
	{/if}
</div>
