<script>
	let { children } = $props();
</script>

<th
	class="pl-4 bg-grayblue-light dark:bg-gray-800/60 w-48 py-4 border-hidden rounded-md transition-colors duration-200"
>
	<span class="block font-bold text-slate-600 dark:text-gray-200 text-left transition-colors duration-200">
		{@render children?.()}
	</span>
</th>
