<script>
	// The lists of an allow listing with copy on each value, see
	// allowListingSections. The exact entries choice is the "exact" slot,
	// an admin checkbox when the slot is left out.
	import Note from '$lib/components/Note.svelte';
	import CopyCell from '$lib/components/table/CopyCell.svelte';
	import CheckboxField from '$lib/components/CheckboxField.svelte';

	let { sections = [], showExact = $bindable(), exact = undefined } = $props();
	if (showExact === undefined) showExact = false;

	const labelCls = 'text-sm font-semibold text-pc-darkblue dark:text-white';
</script>

{#each sections as section}
	<div data-allow-listing-section={section.isURLs ? 'urls' : section.label}>
		<p class={labelCls}>{section.label}</p>
		{#if section.isURLs}
			{#each section.hints as hint}
				<p class="mt-1 text-sm text-gray-600 dark:text-gray-400">{hint}</p>
			{/each}
			{#if exact}
				{@render exact()}
			{:else}
				<CheckboxField inline plain bind:value={showExact}>Show exact entries</CheckboxField>
			{/if}
		{/if}
		{#if section.values.length}
			<ul class="mt-1">
				{#each section.values as value}
					<li><CopyCell text={value} /></li>
				{/each}
			</ul>
		{:else}
			<Note boxed class="mt-1">{section.empty}</Note>
		{/if}
		{#if section.notes.length}
			<ul class="mt-2 space-y-2">
				{#each section.notes as note}
					<li><Note boxed>{note}</Note></li>
				{/each}
			</ul>
		{/if}
	</div>
{/each}
