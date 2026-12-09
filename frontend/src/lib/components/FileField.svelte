<script>
	import { onMount } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';

	// bind a element to this component input field
	// use like <TextField bind:bindTo={varYouWantToBindTheInputFieldTo} />
	let {
		bindTo = $bindable(),
		// placeholder
		placeholder = '',
		resets = true, // reset value on parent form reset
		toolTipText = '',
		optional = false,
		required = false,
		multiple = false,
		name = 'files',
		accept = '*',
		disabled = false,
		// pages look up the input by this id, so the default stays 'files'
		id = 'files',
		// fills the column on every screen size instead of a fixed width from sm up
		fullWidth = false,
		onchange = () => {},
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// bind to parent form element, if there is one
	let parentForm = null;
	// listen to parent form reset event, if one exists
	let parentFormResetListener = null;

	onMount(() => {});

	$effect(() => {
		if (!bindTo || parentForm || !resets) {
			return;
		}
		const form = bindTo.closest('form');
		if (!form) {
			return;
		}
		parentForm = form;
		parentFormResetListener = (event) => {
			event.preventDefault();
		};
		form.addEventListener('reset', parentFormResetListener);
		return () => {
			form.removeEventListener('reset', parentFormResetListener);
			parentForm = null;
		};
	});
</script>

<label for={id} class="flex flex-col py-2 w-full" class:sm:w-60={!fullWidth}>
	{#if children || toolTipText.length > 0 || optional === true}
		<FieldLabel {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	{/if}
	<input
		{id}
		type="file"
		{name}
		{accept}
		bind:this={bindTo}
		{onchange}
		autocomplete="off"
		{multiple}
		{required}
		{placeholder}
		{disabled}
		class="w-full min-w-0 text-sm rounded-md border border-gray-300 dark:border-gray-600 bg-white dark:bg-gray-900/60 text-gray-700 dark:text-gray-300 p-1.5 cursor-pointer transition-colors duration-200
			file:mr-3 file:px-4 file:py-1.5 file:rounded-md file:border-0 file:text-sm file:font-semibold file:text-white file:bg-cta-blue hover:file:bg-active-blue file:cursor-pointer
			focus:outline-none focus-visible:border-cta-blue focus-visible:ring-2 focus-visible:ring-cta-blue/30 dark:focus-visible:border-highlight-blue dark:focus-visible:ring-highlight-blue/30
			disabled:opacity-50 disabled:cursor-not-allowed file:disabled:cursor-not-allowed"
	/>
</label>
