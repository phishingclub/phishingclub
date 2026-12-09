<script>
	import Button from '$lib/components/Button.svelte';
	import { ACCENT_BUTTON } from '$lib/portal/format.js';
	import PortalHeadTitle from './PortalHeadTitle.svelte';

	// with onRetry the failure may pass on its own, so the page offers a retry
	let { onRetry = null } = $props();
	let retrying = $state(false);

	const retry = async () => {
		if (retrying) return;
		retrying = true;
		try {
			await onRetry();
		} finally {
			retrying = false;
		}
	};
</script>

<PortalHeadTitle title="Unavailable" />
<main class="min-h-screen flex items-center justify-center px-6 bg-white dark:bg-gray-900">
	<div class="max-w-md text-center">
		<h1 class="text-2xl sm:text-3xl font-bold uppercase text-gray-600 dark:text-gray-300">
			Portal unavailable
		</h1>
		{#if onRetry}
			<div class="mt-6 flex justify-center">
				<Button backgroundColor={ACCENT_BUTTON} disabled={retrying} onclick={retry}>Try again</Button>
			</div>
		{/if}
	</div>
</main>
