<script>
	let { bindTo = $bindable(), onsubmit = () => {}, children } = $props();
	if (bindTo === undefined) bindTo = null;
</script>

<form
	onsubmit={(e) => {
		e.preventDefault();
		onsubmit(e);
	}}
	class="col-start-1 col-span-3 row-start-1 row-span-5 py-8 flex-col flex sm:flex-col md:flex-col lg:flex-row justify-start bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 transition-colors duration-200"
	bind:this={bindTo}
>
	{@render children?.()}
</form>
