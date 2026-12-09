<script module>
	let instanceCount = 0;
</script>

<script>
	// a list filter in the table toolbar, styled like the rows per page select
	let {
		label,
		/** @type {Array<{value: string, label: string}>} */
		options = [],
		// the label of the empty value that shows every row
		allLabel = 'All',
		value = $bindable(),
		// the id of the select, a generated one when not given
		id = '',
		// extra classes for the select, for example a max width for long option names
		css = '',
		onchange
	} = $props();
	if (value === undefined) value = '';

	const generatedId = `table-filter-${++instanceCount}`;
	const selectId = $derived(id || generatedId);
</script>

<div class="flex items-center gap-2">
	<label for={selectId} class="text-gray-600 dark:text-gray-400 transition-colors duration-200"
		>{label}:</label
	>
	<div class="relative">
		<select
			class="pc-table-filter appearance-none bg-grayblue-light dark:bg-gray-900/60 py-1.5 pl-3 pr-9 rounded-md text-slate-800 dark:text-gray-300 border border-transparent dark:border-gray-700 cursor-pointer transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 {css}"
			id={selectId}
			bind:value
			onchange={() => onchange?.(value)}
		>
			<option value="">{allLabel}</option>
			{#each options as option}
				<option value={option.value}>{option.label}</option>
			{/each}
		</select>
		<img
			class="absolute pointer-events-none w-3 right-3 top-1/2 -translate-y-1/2"
			src="/arrow.svg"
			alt=""
			aria-hidden="true"
		/>
	</div>
</div>
