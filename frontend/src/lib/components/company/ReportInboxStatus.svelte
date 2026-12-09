<script>
	import StatusBadge from '$lib/components/StatusBadge.svelte';

	// status pill for a report inbox, shared by the settings card, the company card and the modal.
	// inbox is the GET response data, or null when no inbox is configured.
	// show the last error under the pill
	let { inbox = null, showError = true } = $props();

	let status = $derived(
		!inbox ? 'none' : !inbox.enabled ? 'disabled' : inbox.lastError ? 'error' : 'active'
	);

	const LABELS = {
		none: 'Not configured',
		disabled: 'Disabled',
		error: 'Error',
		active: 'Active'
	};

	const TONES = {
		none: 'neutral',
		disabled: 'neutral',
		error: 'danger',
		active: 'success'
	};
</script>

<div>
	<div class="text-sm flex items-center gap-2">
		<span class="text-gray-500 dark:text-gray-400">Status</span>
		<StatusBadge tone={TONES[status]}>{LABELS[status]}</StatusBadge>
	</div>
	{#if showError && status === 'error'}
		<p
			class="mt-2 text-xs text-red-700 dark:text-red-400 line-clamp-2 break-words"
			title={inbox.lastError}
		>
			{inbox.lastError}
		</p>
	{/if}
</div>
