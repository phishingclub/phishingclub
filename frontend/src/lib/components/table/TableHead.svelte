<script>
	let { children } = $props();
</script>

<thead class="table-header-group bg-white dark:bg-gray-900/60 transition-colors duration-200">
	{@render children?.()}
</thead>
