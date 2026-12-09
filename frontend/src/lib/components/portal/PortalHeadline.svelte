<script>
	// The page title of the portal: the admin Headline without the guide link.
	// keeps data such as names in their real case
	let { preserveCase = false, children } = $props();
</script>

<div class="min-w-0 min-h-[2.625rem] flex items-center">
	<h1
		class="min-w-0 break-words text-2xl sm:text-3xl text-gray-600 dark:text-gray-300 font-bold transition-colors duration-200"
		class:uppercase={!preserveCase}
	>
		{@render children?.()}
	</h1>
</div>
