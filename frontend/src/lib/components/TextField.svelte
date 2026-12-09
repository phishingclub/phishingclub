<script module>
	let fieldCounter = 0;
</script>

<script>
	import { onDestroy, onMount } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';

	let {
		// bind a element to this component input field
		// use like <TextField bind:bindTo={varYouWantToBindTheInputFieldTo} />
		bindTo = $bindable(),
		// placeholder
		placeholder = '',
		defaultValue = '', // default checkbox value
		value = $bindable(), // for binding value
		resets = true, // reset value on parent form reset
		toolTipText = '',
		optional = false,
		readonly = false,
		required = false,
		disabled = false,
		min = null,
		max = null,
		minLength = null,
		maxLength = null,
		width = 'medium',
		pattern = null,
		id = null,
		onBlur = () => {},
		error = false,
		// id of the help or error text that describes the field
		ariaDescribedBy = null,
		// type can only be set initially
		type = 'text',
		onclick = undefined,
		onkeyup = undefined,
		onkeydown = undefined,
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	// the label points at the field, else a click on the label text goes to
	// the first button inside it, the ToolTip
	const fallbackId = `text-field-${++fieldCounter}`;
	let inputId = $derived(id ?? fallbackId);
	let inputType = $state('text');

	// bind to parent form element, if there is one
	let parentForm = null;
	// listen to parent form reset event, if one exists
	let parentFormResetListener = null;

	onMount(() => {
		value = value ?? defaultValue;
		inputType = type;
	});

	$effect(() => {
		if (!parentForm && resets) {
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
		if (parentFormResetListener && resets) {
			parentForm.removeEventListener('reset', parentFormResetListener);
		}
	});
</script>

<label
	for={inputId}
	class="flex flex-col py-2"
	class:w-full={width !== 'small'}
	class:sm:w-auto={width === 'medium' || width === 'large'}
>
	<FieldLabel {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	<input
		{...{ type: inputType }}
		id={inputId}
		aria-invalid={error ? 'true' : undefined}
		aria-describedby={ariaDescribedBy || undefined}
		bind:this={bindTo}
		bind:value
		autocomplete="off"
		title={value}
		{onclick}
		onblur={onBlur}
		{onkeyup}
		{onkeydown}
		{min}
		{max}
		minlength={minLength}
		maxlength={maxLength}
		{disabled}
		{readonly}
		{required}
		{placeholder}
		{pattern}
		class="text-ellipsis rounded-md py-2 px-3 border font-normal transition-colors duration-200 focus:outline-none focus:ring-2 disabled:opacity-60 disabled:cursor-not-allowed {readonly
			? 'cursor-default bg-gray-100 dark:bg-gray-800 text-gray-500 dark:text-gray-400 border-dashed border-gray-300 dark:border-gray-600 focus:ring-gray-300/40 dark:focus:ring-gray-600/40'
			: 'bg-grayblue-light dark:bg-gray-900/60 text-slate-800 dark:text-gray-300'} {error
			? 'border-red-500 dark:border-red-400 focus:border-red-500 focus:ring-red-500/30 dark:focus:ring-red-400/30'
			: readonly
				? ''
				: 'border-transparent dark:border-gray-700 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30'}"
		class:w-24={width === 'small'}
		class:w-full={width === 'full' || width === 'large' || width === 'medium'}
		class:sm:w-60={width === 'medium'}
		class:sm:w-80={width === 'large'}
		class:max-w-full={width === 'large'}
		class:readonly
	/>
</label>
