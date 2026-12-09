<script>
	import { displayMode, isShown } from '$lib/store/displayMode';

	/**
	 * what mode should this content be visible in, see isShown
	 * @type {'whitebox' | 'blackbox' | 'simulation' | 'both'}
	 */
	let { show = 'blackbox', children } = $props();

	const shouldShow = $derived(isShown(show, $displayMode));
</script>

{#if shouldShow}
	{@render children?.()}
{/if}
