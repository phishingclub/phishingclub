<script>
	let { children } = $props();
</script>

<th
	class="px-4 bg-grayblue-light dark:bg-gray-800/60 w-32 py-4 border-hidden transition-colors duration-200"
>
	<span
		class="block font-bold text-slate-600 dark:text-gray-200 text-center transition-colors duration-200"
	>
		{@render children?.()}
	</span>
</th>
