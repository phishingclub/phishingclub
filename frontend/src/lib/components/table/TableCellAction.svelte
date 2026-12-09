<script>
	let { children } = $props();
</script>

<td class="pc-sticky-action text-center border-hidden px-1">
	<div class="flex justify-center text-slate-600 dark:text-gray-200 transition-colors duration-200">
		{@render children?.()}
	</div>
</td>
