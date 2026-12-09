<script module>
	let checkboxCounter = 0;
</script>

<script>
	import { onMount } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';

	let {
		bindTo = $bindable(),
		defaultValue = false,
		value = $bindable(),
		toolTipText = '',
		optional = false,
		id = null,
		inline = false,
		disabled = false,
		// a small normal weight label, for a toolbar
		plain = false,
		onchange = () => {},
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	// the label points at the checkbox, else a click on the label text goes to
	// the first button inside it, the ToolTip, and the box never toggles
	const fallbackId = `checkbox-field-${++checkboxCounter}`;
	const inputId = $derived(id ?? fallbackId);

	let parentForm = null;
	let parentFormResetListener = null;

	onMount(() => {
		if (value === null) {
			value = defaultValue;
		}
	});

	$effect(() => {
		if (!bindTo || parentForm) {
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

<label
	for={inputId}
	class="flex py-2 w-full sm:w-60"
	class:flex-col={!inline}
	class:flex-row={inline}
	class:items-center={inline}
	class:opacity-50={disabled}
	class:cursor-not-allowed={disabled}
>
	<FieldLabel {toolTipText} {optional} {plain}>{@render children?.()}</FieldLabel>
	<span class="block mt-1" class:mt-0={inline} class:ml-3={inline}>
		<span
			class="relative inline-flex items-center"
			class:cursor-pointer={!disabled}
			class:cursor-not-allowed={disabled}
		>
			<input
				id={inputId}
				type="checkbox"
				class="peer sr-only"
				bind:this={bindTo}
				bind:checked={value}
				{onchange}
				{disabled}
			/>
			<span
				class="w-5 h-5 border-2 rounded flex items-center justify-center transition-all duration-200 ease-in-out
					border-slate-300 dark:border-gray-600 bg-slate-50 dark:bg-gray-900/60
					peer-checked:border-cta-blue peer-checked:bg-cta-blue dark:peer-checked:border-highlight-blue dark:peer-checked:bg-highlight-blue
					peer-focus-visible:ring-2 peer-focus-visible:ring-cta-blue peer-focus-visible:ring-offset-2 peer-focus-visible:ring-offset-white
					dark:peer-focus-visible:ring-highlight-blue dark:peer-focus-visible:ring-offset-gray-800"
				aria-hidden="true"
			>
				{#if value}
					<svg class="w-3 h-3 text-white" fill="none" stroke="currentColor" viewBox="0 0 24 24">
						<path
							stroke-linecap="round"
							stroke-linejoin="round"
							stroke-width="3"
							d="M5 13l4 4L19 7"
						/>
					</svg>
				{/if}
			</span>
		</span>
	</span>
</label>
