<script module>
	let fieldCounter = 0;
</script>

<script>
	import { onDestroy, onMount } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';

	let {
		// bind a element to this component input field
		// use like <Textarea bind:bindTo={varYouWantToBindTheInputFieldTo} />
		bindTo = $bindable(),
		// placeholder
		placeholder = '',
		defaultValue = '', // default checkbox value
		value = $bindable(), // for binding value
		toolTipText = '',
		readonly = false,
		resize = true,
		required = false,
		minLength = null,
		maxLength = null,
		id = null,
		fullWidth = false,
		height = 'small',
		optional = false,
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	// the label points at the field, else a click on the label text goes to
	// the first button inside it, the ToolTip
	const fallbackId = `textarea-field-${++fieldCounter}`;
	let inputId = $derived(id ?? fallbackId);

	// bind to parent form element, if there is one
	let parentForm = null;
	// listen to parent form reset event, if one exists
	let parentFormResetListener = null;

	onMount(() => {
		value = value ?? defaultValue;
	});

	$effect(() => {
		if (!parentForm) {
			parentForm = bindTo.closest('form');
			if (!parentForm) {
				return;
			}
			parentFormResetListener = parentForm.addEventListener('reset', (event) => {
				event.preventDefault();
				value = defaultValue;
			});
		}
	});

	onDestroy(() => {
		if (parentFormResetListener) {
			parentForm.removeEventListener('reset', parentFormResetListener);
		}
	});
</script>

<label for={inputId} class="flex flex-col py-2 w-full" class:sm:w-60={!fullWidth}>
	<FieldLabel {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	<textarea
		id={inputId}
		bind:this={bindTo}
		bind:value
		{required}
		minlength={minLength}
		maxlength={maxLength}
		{readonly}
		{placeholder}
		class="py-2 px-3 rounded-md border font-normal transition-colors duration-200 focus:outline-none focus:ring-2 {readonly
			? 'cursor-default bg-gray-100 dark:bg-gray-800 text-gray-500 dark:text-gray-400 border-dashed border-gray-300 dark:border-gray-600 focus:ring-gray-300/40 dark:focus:ring-gray-600/40'
			: 'bg-grayblue-light dark:bg-gray-900/60 text-slate-800 dark:text-gray-300 border-transparent dark:border-gray-700 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30'}"
		class:h-16={height === 'small'}
		class:h-28={height === 'medium'}
		class:h-48={height === 'large'}
		class:resize-none={!resize}
	></textarea>
</label>
