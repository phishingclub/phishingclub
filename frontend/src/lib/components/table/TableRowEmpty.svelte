<script>
	let { children } = $props();
</script>

<tr class="table-row bg-white dark:bg-gray-900/40 h-4 transition-colors duration-200">
	{@render children?.()}
</tr>
