<script>
	let { children } = $props();
</script>

<th
	class="pc-sticky-action w-24 min-w-24 px-2 py-4 border-hidden transition-colors duration-200"
>
	<span
		class="block font-bold text-slate-600 dark:text-gray-200 text-center transition-colors duration-200"
	>
		{@render children?.()}
	</span>
</th>
