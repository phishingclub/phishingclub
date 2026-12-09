<script>
	let {
		bindTo = $bindable(),
		fullHeight = false,
		fullWidth = false,
		onsubmit = () => {},
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
</script>

<form
	onsubmit={(e) => {
		e.preventDefault();
		onsubmit(e);
	}}
	class="flex flex-col max-w-full bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 transition-colors duration-200"
	class:w-60={!fullWidth}
	class:h-full={fullHeight}
	class:w-full={fullWidth}
	bind:this={bindTo}
>
	{@render children?.()}
</form>
