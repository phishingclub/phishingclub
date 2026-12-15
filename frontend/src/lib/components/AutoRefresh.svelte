<script>
	import { autoRefreshStore, getPageAutoRefresh, setPageAutoRefresh } from '$lib/store/autoRefresh';
	import { onDestroy, onMount } from 'svelte';
	import { page } from '$app/stores';
	import TextFieldSelect from './TextFieldSelect.svelte';
	import { BiMap } from '$lib/utils/maps';
	import { activeFormElement } from '$lib/store/activeFormElement';

	let {
		onRefresh,
		isLoading = false,
		pageId: pageIdProp = undefined,
		// a small normal weight label, for a toolbar
		plain = false,
		// a reason text. While set, nothing refreshes, the selector is disabled
		// and the reason shows as its tooltip. The saved interval is kept.
		pausedReason = ''
	} = $props();

	// fixed when the component is created, so a route change while the page
	// is closing cannot save the old page's interval under the new route
	// svelte-ignore state_referenced_locally
	const pageId = pageIdProp ?? JSON.stringify($page.route);

	const options = new BiMap({
		Disabled: '0',
		'5s': '5000',
		'30s': '30000',
		'1m': '60000',
		'5m': '300000'
	});

	let intervalId;
	let initialized = $state(false);

	function handleIntervalChange(optKey) {
		const value = Number(options.byKey(optKey));
		// batch the update to prevent multiple reactive triggers
		autoRefreshStore.set({
			enabled: value > 0,
			interval: value
		});
	}

	const startAutoRefresh = () => {
		stopAutoRefresh();
		if (!pausedReason && $autoRefreshStore.enabled && $autoRefreshStore.interval > 0) {
			intervalId = setInterval(async () => {
				// skip refresh if disabled, loading, or a dropdown is open
				if (!$autoRefreshStore.enabled || isLoading || $activeFormElement !== null) return;
				await onRefresh();
			}, $autoRefreshStore.interval);
		}
	};

	const stopAutoRefresh = () => {
		if (intervalId) {
			clearInterval(intervalId);
			intervalId = null;
		}
	};

	// reactive statement to handle store changes and persist to localStorage
	$effect(() => {
		if (initialized && $autoRefreshStore) {
			startAutoRefresh();
			if (pageId) {
				setPageAutoRefresh(pageId, $autoRefreshStore);
			}
		}
	});

	onMount(() => {
		// load saved settings from localStorage only once on mount
		if (pageId) {
			const settings = getPageAutoRefresh(pageId);
			autoRefreshStore.set(settings);
		}
		// mark as initialized to enable reactive statement which will start auto-refresh
		initialized = true;
	});

	onDestroy(() => {
		stopAutoRefresh();
	});
</script>

<div class="flex shrink-0 items-center gap-2">
	<span
		class="{plain
			? 'font-normal text-sm'
			: 'font-semibold'} text-slate-600 dark:text-gray-300 transition-colors duration-200 whitespace-nowrap"
		aria-hidden="true">Auto-Refresh</span
	>
	<div title={pausedReason}>
		<TextFieldSelect
			id="autoRefresh"
			value={pausedReason
				? 'Disabled'
				: $autoRefreshStore.enabled
					? options.byValue($autoRefreshStore.interval.toString())
					: 'Disabled'}
			onSelect={handleIntervalChange}
			options={options.keys()}
			inline={true}
			hideLabel={true}
			placeholder="Auto-Refresh"
			size={'small'}
			disabled={!!pausedReason}
			inputTitle={pausedReason}
		></TextFieldSelect>
	</div>
</div>
