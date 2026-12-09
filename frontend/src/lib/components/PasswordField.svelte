<script module>
	let fieldCounter = 0;
</script>

<script>
	import { onDestroy, onMount } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';

	// use like <PasswordField bind:bindTo={varYouWantToBindTheInputFieldTo} />
	let {
		bindTo = $bindable(),
		// placeholder
		defaultValue = '', // default checkbox value
		value = $bindable(), // for binding value
		toolTipText = '',
		optional = false,
		placeholder = '',
		required = false,
		minLength = null,
		maxLength = null,
		id = null,
		/** @type {'medium'|'large'|'full'} */
		width = 'medium',
		onkeyup = undefined,
		children = undefined
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;
	// the label points at the field, else a click on the label text goes to
	// the first button inside it, the ToolTip
	const fallbackId = `password-field-${++fieldCounter}`;
	let inputId = $derived(id ?? fallbackId);

	let parentForm = null;
	let parentFormResetListener = null;
	let viewPassword = $state(true);

	onMount(() => {
		value = value ?? defaultValue;
	});

	$effect(() => {
		if (!parentForm && bindTo) {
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
	const toggleView = () => {
		viewPassword = !viewPassword;
	};
</script>

<label
	for={inputId}
	class="flex flex-col py-2 w-full"
	class:sm:w-60={width === 'medium'}
	class:sm:w-80={width === 'large'}
>
	<FieldLabel {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	<div class="relative flex items-center">
		{#if viewPassword}
			<input
				id={inputId}
				type="password"
				bind:this={bindTo}
				bind:value
				{onkeyup}
				{placeholder}
				autocomplete="off"
				minlength={minLength}
				maxlength={maxLength}
				{required}
				class="text-ellipsis w-full rounded-md py-2 pl-3 pr-11 text-slate-800 dark:text-gray-300 bg-grayblue-light dark:bg-gray-900/60 border border-transparent dark:border-gray-700 font-normal transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
			/>
		{:else}
			<input
				id={inputId}
				{onkeyup}
				type="text"
				bind:this={bindTo}
				bind:value
				minlength={minLength}
				maxlength={maxLength}
				{placeholder}
				autocomplete="off"
				{required}
				class="text-ellipsis w-full rounded-md py-2 pl-3 pr-11 text-slate-800 dark:text-gray-300 bg-grayblue-light dark:bg-gray-900/60 border border-transparent dark:border-gray-700 font-normal transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
			/>
		{/if}
		<button
			type="button"
			aria-label={viewPassword ? 'Show value' : 'Hide value'}
			aria-pressed={!viewPassword}
			title={viewPassword ? 'Show value' : 'Hide value'}
			class="absolute right-1 inline-flex h-8 w-8 items-center justify-center rounded-md opacity-60 hover:opacity-100 focus:outline-none focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue transition-opacity duration-200"
			onclick={(e) => {
				e.preventDefault();
				toggleView();
			}}
		>
			<img
				src={viewPassword ? '/view.svg' : '/toggle-view.svg'}
				alt=""
				aria-hidden="true"
				class="w-6 h-auto dark:filter dark:brightness-0 dark:invert"
			/>
		</button>
	</div>
</label>
