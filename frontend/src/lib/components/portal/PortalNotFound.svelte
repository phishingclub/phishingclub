<script>
	// shown in a page when its record is missing or out of reach
	export let back = '/dashboard/';
	export let backLabel = 'Back to the dashboard';
</script>

<div class="py-16 text-center">
	<h1 class="text-2xl sm:text-3xl font-bold uppercase text-gray-600 dark:text-gray-300">
		Not found
	</h1>
	<a href={back} class="pc-focus portal-link mt-6 inline-block rounded-sm font-semibold">{backLabel}</a>
</div>
