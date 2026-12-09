<script module>
	let instanceCount = 0;
</script>

<script>
	import FieldLabel from './form/FieldLabel.svelte';
	import { addToast } from '$lib/store/toast';
	import { utc_yyyy_mm_dd } from '$lib/utils/api-utils';

	// bind a element to this component input field
	// use like <DateField bind:bindToDate={varYouWantToBindTheInputFieldTo} />
	let {
		bindTo = $bindable(),
		defaultValue = null, // default checkbox value
		value = $bindable(), // for binding value - this will contain the ISO string
		resets = true, // reset value on parent form reset
		onChange = (value) => {},
		toolTipText = '',
		optional = false,
		disabled = false,
		required = false,
		min = '',
		noLabel = false,
		labelWidth = 'large',
		inputWidth = 'medium',
		textAlign = 'left',
		id = null,
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	const labelId = `date-label-${++instanceCount}`;

	// bind to parent form element, if there is one
	let parentForm = null;
	// listen to parent form reset event, if one exists
	let parentFormResetListener = null;

	if (value instanceof Date) {
		value = utc_yyyy_mm_dd(value);
	}

	$effect(() => {
		// handle reset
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
			value = defaultValue;
		};
		form.addEventListener('reset', parentFormResetListener);
		return () => {
			form.removeEventListener('reset', parentFormResetListener);
			parentForm = null;
		};
	});
</script>

{#if !noLabel}
	<div
		class="flex flex-col py-2"
		class:w-20={labelWidth === 'small'}
		class:w-32={labelWidth === 'medium'}
		class:w-60={labelWidth === 'large'}
	>
		<FieldLabel id={labelId} {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	</div>
{:else}
	<span id={labelId} class="sr-only">{@render children?.()}</span>
{/if}
<div class="flex flex-row">
	<input
		type="date"
		{id}
		{min}
		bind:this={bindTo}
		bind:value
		onchange={onChange}
		onselect={onChange}
		{required}
		{disabled}
		autocomplete="off"
		aria-labelledby={labelId}
		class="date-field-input rounded-md py-2 px-2 text-slate-800 dark:text-gray-300 bg-grayblue-light dark:bg-gray-900/60 border border-transparent dark:border-gray-700 font-normal transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 disabled:opacity-60 disabled:cursor-not-allowed"
		class:text-left={textAlign == 'left'}
		class:text-center={textAlign == 'center'}
		class:text-right={textAlign == 'right'}
		class:w-44={inputWidth === 'medium'}
		class:w-60={inputWidth === 'large'}
	/>
</div>
