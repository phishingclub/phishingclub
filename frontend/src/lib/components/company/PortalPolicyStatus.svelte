<script>
	import StatusBadge from '$lib/components/StatusBadge.svelte';
	import { untrack } from 'svelte';
	import { api } from '$lib/api/apiProxy.js';
	import { fetchAllRows } from '$lib/utils/api-utils';
	import { PORTAL_POLICY_FIELDS, PORTAL_POLICY_LABELS, isSet, valueText } from '$lib/utils/portalPolicy.js';

	// status and the fields a stored portal policy sets, for the settings
	// cards. row is the stored row, null when none is stored. companyId is
	// the company of the row, null for the global row.
	let { row = null, companyId = null } = $props();

	// the allowed flag of each network filter the row uses, for the type
	let allowedByID = $state.raw({});
	let loadedFor = null;
	const loadFilterTypes = async (key) => {
		try {
			const lists = await fetchAllRows((options) =>
				api.allowDeny.getAllOverview(options, companyId)
			);
			if (loadedFor !== key) return;
			allowedByID = Object.fromEntries((lists ?? []).map((l) => [l.id, l.allowed]));
		} catch (e) {
			console.error('failed to load the network filters', e);
		}
	};
	let filterIDs = $derived(row?.allowDenyIDs ?? []);
	$effect.pre(() => {
		const key = `${companyId ?? ''}:${filterIDs.join(',')}`;
		if (filterIDs.length && key !== loadedFor) {
			loadedFor = key;
			untrack(() => loadFilterTypes(key));
		}
	});

	let items = $derived(
		PORTAL_POLICY_FIELDS.filter((f) => isSet(row?.[f])).map((f) => ({
			label: PORTAL_POLICY_LABELS[f],
			value: valueText(f, row[f], allowedByID)
		}))
	);
</script>

<div>
	<div class="text-sm flex items-center gap-2" id="portal-policy-status">
		<span class="text-gray-500 dark:text-gray-400">Status</span>
		{#if items.length}
			<StatusBadge tone="info">Custom ({items.length})</StatusBadge>
		{:else}
			<StatusBadge tone="neutral">Default</StatusBadge>
		{/if}
	</div>
	{#if items.length}
		<dl class="mt-3 space-y-1 text-sm">
			{#each items as item}
				<div class="flex flex-wrap gap-x-2">
					<dt class="text-gray-500 dark:text-gray-400">{item.label}</dt>
					<dd class="text-gray-800 dark:text-gray-200">{item.value}</dd>
				</div>
			{/each}
		</dl>
	{/if}
</div>
