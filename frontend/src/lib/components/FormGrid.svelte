<script>
	import { onMount, onDestroy } from 'svelte';

	let {
		bindTo = $bindable(),
		isSubmitting = false,
		novalidate = false,
		modalMode = null, // 'create', 'update', 'copy'
		onsubmit = () => {},
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;

	let formElement = $state.raw(null);

	$effect.pre(() => {
		if (formElement) {
			bindTo = formElement;
		}
	});

	function handleKeydown(event) {
		if (event.ctrlKey && event.key === 's') {
			// trigger if the form or its descendants have focus and we're in create, update, or copy mode
			if (
				(modalMode === 'create' || modalMode === 'update' || modalMode === 'copy') &&
				formElement &&
				formElement.contains(document.activeElement)
			) {
				event.preventDefault();
				event.stopPropagation();
				event.stopImmediatePropagation();
				// dispatch to our event handler, not native form submit
				onsubmit({ saveOnly: true });
			}
		}
	}

	onMount(() => {
		window.addEventListener('keydown', handleKeydown);
	});

	onDestroy(() => {
		window.removeEventListener('keydown', handleKeydown);
	});
</script>

<form
	onsubmit={(e) => {
		e.preventDefault();
		onsubmit(e);
	}}
	class="form-grid flex flex-col w-full h-full min-w-0 bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 transition-colors duration-200"
	class:opacity-70={isSubmitting}
	bind:this={formElement}
	{novalidate}
>
	{@render children?.()}
</form>

<style>
	/* the first block fills spare height, which fullscreen editors rely on */
	.form-grid > :global(:first-child) {
		flex: 1 1 auto;
		min-height: 0;
	}
</style>
