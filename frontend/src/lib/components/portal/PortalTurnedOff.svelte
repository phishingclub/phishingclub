<script>
	// shown in a page when the record exists but the portal policy turned its
	// view off; a hidden or missing record shows PortalNotFound instead
	export let back = '/dashboard/';
	export let backLabel = 'Back to the dashboard';
</script>

<div class="py-16 text-center">
	<h1 class="text-2xl sm:text-3xl font-bold uppercase text-gray-600 dark:text-gray-300">
		Turned off
	</h1>
	<a href={back} class="pc-focus portal-link mt-6 inline-block rounded-sm font-semibold">{backLabel}</a>
</div>
