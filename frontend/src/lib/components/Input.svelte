<script>
	// a label over a text input, the value is set on every key up. With submitOnEnter
	// the Enter key submits the form around it. Used by the login form

	// props
	let {
		fieldName = '',
		type = 'text',
		value = $bindable(),
		element = $bindable(),
		submitOnEnter = false // controls Enter behavior
	} = $props();
	if (value === undefined) value = '';
	if (element === undefined) element = {};
</script>

<div class="flex flex-col w-full p-4 h-24">
	<label
		for={fieldName}
		class="text-md font-semibold font-titilium text-pc-darkblue dark:text-gray-300"
		>{fieldName}</label
	>
	<input
		bind:this={element}
		onkeyup={(event) => {
			const t = /** @type {HTMLInputElement} */ (event.target);
			value = t.value;
			// If submitOnEnter is true and Enter was pressed, submit the closest form
			if (submitOnEnter && event.key === 'Enter') {
				const form = /** @type {HTMLElement} */ (event.target).closest('form');
				if (form) {
					form.requestSubmit();
				}
			}
		}}
		{value}
		required
		autocomplete="off"
		{type}
		id={fieldName}
		name={fieldName}
		class="w-full p-2 rounded border border-transparent bg-pc-lightblue dark:bg-gray-900/60 dark:border-gray-700 dark:text-gray-300 transition-colors duration-200 focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30"
	/>
</div>
