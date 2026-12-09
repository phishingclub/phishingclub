<script>
	/** @type {{ value: String | Date, hideHours?: boolean }} */
	let { value, hideHours = false } = $props();
	let date = $state.raw(null);
	$effect.pre(() => {
		if (typeof value === 'string') {
			if (value.length > 0) {
				date = new Date(value);
			}
		} else {
			date = value;
		}
	});
</script>

<div class="text-gray-900 dark:text-gray-100 transition-colors duration-200">
	{#if date}
		{#if !hideHours}
			{date.toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' })}
		{:else}
			{date.toLocaleDateString()}
		{/if}
	{/if}
</div>
