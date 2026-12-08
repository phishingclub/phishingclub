<script>
	// one outcome of a recipient in a table cell: Yes when it happened, a dash
	// when not. The time, when the server gives one, shows on hover.
	import { formatDateTime } from '$lib/portal/format.js';

	export let done = false;
	export let at = null;
</script>

<td
	class="pc-cell pl-4 pr-4 text-ellipsis whitespace-nowrap overflow-hidden max-w-0 text-slate-600 dark:text-gray-200"
>
	{#if done}
		<span title={at ? formatDateTime(at) : undefined}>Yes</span>
	{:else}
		<span class="text-slate-400 dark:text-gray-500">-</span>
	{/if}
</td>
