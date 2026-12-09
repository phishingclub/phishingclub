<script>
	let {
		center = false,
		square = false,
		// deterministic placeholder width so the skeleton keeps the same calm shape
		// across reloads instead of reshuffling on every mount
		index = 0
	} = $props();
	const widths = ['w-16', 'w-20', 'w-24'];
	const height = $derived(square ? 'w-4' : 'h-4');
	const width = $derived(square ? 'h-4' : widths[index % widths.length]);
	const gradient = $derived(
		square
			? 'bg-gray-300 dark:bg-gray-600'
			: 'from-gray-300 dark:from-gray-600 to-transparent bg-gradient-to-r'
	);
</script>

{#if center}
	<div class="flex items-center justify-center">
		<div class="{width} {height} {gradient} transition-colors duration-200">&nbsp;</div>
	</div>
{:else}
	<div class="{width} {height} {gradient} transition-colors duration-200">&nbsp;</div>
{/if}
