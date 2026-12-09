<script>
	import { onDestroy, onMount, untrack } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';
	import { activeFormElementSubscribe } from '$lib/store/activeFormElement';

	let {
		_id = Symbol(),
		id,
		bindTo = $bindable(),
		defaultValue = [],
		value = $bindable(),
		placeholder = 'Select...',
		required = false,
		options = [],
		onSelect = (value) => {},
		onRemove = (value) => {},
		toolTipText = '',
		optional = false,
		hidden = false,
		size = 'normal',
		inline = false,
		// 'full' fills the parent instead of the fixed width from sm
		width = 'medium',
		// marks the field as invalid with a red border
		error = false,
		// id of the help or error text that describes the field
		ariaDescribedBy = null,
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	// Ensure options is always an array
	let optionsArray = $derived(Array.isArray(options) ? options : Array.from(options));

	let showDropdown = $state(false);
	let inputElement = $state.raw(null);
	let dropdownElement = $state.raw(null);
	let justSelected = false;
	let inputValue = $state('');
	let dropdownPosition = $state({ top: 0, left: 0, width: 0 });

	// Simple function to filter options based on input
	const filterOptions = (searchValue) => {
		if (!searchValue) {
			return [...optionsArray];
		}
		return optionsArray.filter(
			(opt) => opt && opt.toLowerCase && opt.toLowerCase().includes(searchValue.toLowerCase())
		);
	};

	// Track if user has typed (for filtering) vs just focused (show all)
	let hasTyped = $state(false);

	// Filtered options - show all on focus, filter only when typed
	let allOptions = $derived(hasTyped ? filterOptions(inputValue) : [...optionsArray]);

	// Handle focus - don't auto-open dropdown
	const handleFocus = () => {
		// Just set focus state, don't open dropdown
		justSelected = false; // Reset the flag
	};

	// Handle click to open dropdown
	const handleClick = () => {
		if (!showDropdown) {
			showDropdown = true;
			hasTyped = false; // Reset typing flag to show all options
			updateDropdownPosition();
		}
	};

	// Handle input changes for filtering
	const handleInput = (e) => {
		inputValue = e.target.value;
		showDropdown = true;
		hasTyped = true; // User has typed, enable filtering
		updateDropdownPosition();
	};

	// Select an option
	const selectOption = (option) => {
		// Check if option is already selected
		if (!value.includes(option)) {
			value = [...value, option];
			onSelect(option);
		}
		inputValue = '';
		showDropdown = false;
		hasTyped = false; // Reset typing flag after selection
		justSelected = true; // Set flag to prevent dropdown reopening
		// Focus the input field after selection without reopening dropdown
		setTimeout(() => {
			if (inputElement) {
				inputElement.focus();
			}
		}, 0);
	};

	// Remove a selected option
	const removeSelectedOption = (event) => {
		const optionToRemove = event.target.dataset.value;
		value = value.filter((item) => item !== optionToRemove);
		onRemove(optionToRemove);
	};

	// Update dropdown position for fixed positioning
	const updateDropdownPosition = () => {
		if (inputElement) {
			const rect = inputElement.getBoundingClientRect();
			dropdownPosition = {
				top: rect.bottom + 4,
				left: rect.left,
				width: rect.width
			};
		}
	};

	// Close dropdown
	const closeDropdown = () => {
		showDropdown = false;
		hasTyped = false; // Reset typing flag when closing
	};

	// Handle blur to close dropdown when tabbing out
	const handleBlur = (e) => {
		// Use setTimeout to allow click events on options to complete first
		setTimeout(() => {
			const focusedElement = document.activeElement;
			const container = inputElement?.closest('.textfield-select-container');

			// If focus moved outside the component, close dropdown
			if (!container?.contains(focusedElement)) {
				closeDropdown();
			}
		}, 100);
	};

	// Handle keyboard navigation
	const handleKeyDown = (e) => {
		if (!showDropdown) {
			if (e.key === 'ArrowDown' || e.key === 'Enter') {
				e.preventDefault();
				handleClick();
				return;
			}
			return;
		}

		if (e.key === 'Escape') {
			e.preventDefault();
			closeDropdown();
			return;
		}

		if (e.key === 'Enter') {
			e.preventDefault();
			if (allOptions.length === 1) {
				selectOption(allOptions[0]);
			}
			return;
		}

		if (e.key === 'ArrowDown') {
			e.preventDefault();
			const firstOption = dropdownElement?.querySelector('button');
			firstOption?.focus();
			return;
		}
	};

	// Handle option keyboard navigation
	const handleOptionKeyDown = (e, option) => {
		if (e.key === 'Tab') {
			// Let tab work normally but close dropdown
			closeDropdown();
			return;
		}

		if (e.key === 'Enter' || e.key === ' ') {
			e.preventDefault();
			selectOption(option);
			return;
		}

		if (e.key === 'Escape') {
			e.preventDefault();
			closeDropdown();
			inputElement?.focus();
			return;
		}

		if (e.key === 'ArrowUp') {
			e.preventDefault();
			const currentButton = e.target;
			const prevButton =
				currentButton.parentElement?.previousElementSibling?.querySelector('button');
			if (prevButton) {
				prevButton.focus();
			} else {
				inputElement?.focus();
			}
			return;
		}

		if (e.key === 'ArrowDown') {
			e.preventDefault();
			const currentButton = e.target;
			const nextButton = currentButton.parentElement?.nextElementSibling?.querySelector('button');
			if (nextButton) {
				nextButton.focus();
			}
			return;
		}
	};

	// Handle clicks outside to close dropdown
	const handleOutsideClick = (e) => {
		if (!showDropdown) return;

		const container = inputElement?.closest('.textfield-select-container');
		if (container && !container.contains(e.target)) {
			closeDropdown();
		}
	};

	// Bind to parent form element
	let parentForm = null;
	let parentFormResetListener = null;

	onMount(() => {
		value = value || defaultValue;
		const unsubscribe = activeFormElementSubscribe(_id, closeDropdown);
		document.addEventListener('click', handleOutsideClick);
		window.addEventListener('scroll', updateDropdownPosition, true);
		window.addEventListener('resize', updateDropdownPosition);

		return () => {
			unsubscribe();
			document.removeEventListener('click', handleOutsideClick);
			window.removeEventListener('scroll', updateDropdownPosition, true);
			window.removeEventListener('resize', updateDropdownPosition);
		};
	});

	$effect(() => {
		if (inputElement) {
			bindTo = inputElement;
		}

		if (!parentForm && inputElement) {
			parentForm = inputElement.closest('form');
			if (parentForm) {
				parentFormResetListener = parentForm.addEventListener('reset', (event) => {
					event.preventDefault();
					value = defaultValue;
				});
			}
		}
	});

	onDestroy(() => {
		if (parentFormResetListener && parentForm) {
			parentForm.removeEventListener('reset', parentFormResetListener);
		}
		document.removeEventListener('click', handleOutsideClick);
		window.removeEventListener('scroll', updateDropdownPosition, true);
		window.removeEventListener('resize', updateDropdownPosition);
	});

	// Generate unique IDs for accessibility
	const comboboxId = untrack(() => id || `textfield-multiselect-${_id.toString()}`);
	const listboxId = `${comboboxId}-listbox`;
	const labelId = `${comboboxId}-label`;

	// Reactive statements for accessibility
	let hasValue = $derived(inputValue && inputValue !== '');
	let ariaExpanded = $derived(showDropdown);
	let displayValue = $derived(value.length > 0 ? `${value.length} selected` : '');
</script>

<div
	class="flex justify-start py-2 textfield-select-container"
	class:hidden
	class:flex-col={!inline}
	class:flex-row={inline}
	class:w-full={!inline && size !== 'small'}
	class:sm:w-auto={!inline && size === 'normal' && width !== 'full'}
>
	<label for={comboboxId} class="flex flex-col relative" class:pr-2={inline}>
		<FieldLabel id={labelId} {toolTipText} {optional}>{@render children?.()}</FieldLabel>
	</label>
	<div class="relative">
		<div
			class="flex items-center relative"
			class:w-28={size == 'small'}
			class:w-full={(size == 'normal' && !inline) || size == 'full'}
			class:sm:w-60={size == 'normal' && !inline && width !== 'full'}
			class:w-60={size == 'normal' && inline}
		>
			<input
				bind:this={inputElement}
				type="text"
				role="combobox"
				id={comboboxId}
				aria-labelledby={labelId}
				aria-expanded={ariaExpanded}
				aria-controls={listboxId}
				aria-autocomplete="list"
				aria-haspopup="listbox"
				aria-invalid={error ? 'true' : undefined}
				aria-describedby={ariaDescribedBy || undefined}
				bind:value={inputValue}
				onfocus={handleFocus}
				onblur={handleBlur}
				oninput={handleInput}
				onkeydown={handleKeyDown}
				onclick={handleClick}
				autocomplete="off"
				class="w-full relative rounded-md py-2 pr-10 text-slate-800 dark:text-gray-300 border border-transparent focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 bg-grayblue-light dark:bg-gray-900/60 dark:border-gray-700 font-normal cursor-pointer focus:cursor-text transition-colors duration-200 {error
					? '!border-red-500 dark:!border-red-400'
					: ''}"
				class:pl-10={showDropdown}
				class:pl-3={!showDropdown}
				placeholder={!hasValue && !showDropdown && value.length === 0
					? placeholder
					: showDropdown
						? ''
						: displayValue}
				required={required && !value.length}
			/>
			<!-- Search icon - visible when dropdown is open -->
			{#if showDropdown}
				<img
					class="absolute w-4 left-3 select-none pointer-events-none z-10"
					src="/search-icon.svg"
					alt=""
					aria-hidden="true"
				/>
			{/if}
			<!-- Clear button for optional fields -->
			{#if optional === true && value.length > 0}
				<button
					class="absolute right-10 z-10"
					type="button"
					aria-label="Clear selection"
					onclick={(e) => {
						e.stopPropagation();
						value = [];
						inputValue = '';
						inputElement?.focus();
					}}
				>
					<img class="w-4" src="/remove-value.svg" alt="" />
				</button>
			{/if}
			<!-- Dropdown arrow -->
			<img
				class="absolute pointer-events-none w-4 right-3"
				class:right-12={optional === true && value.length > 0}
				src="/arrow.svg"
				alt=""
				aria-hidden="true"
			/>
		</div>
		<!-- Dropdown list -->
		{#if showDropdown}
			<div
				bind:this={dropdownElement}
				class="fixed z-[9999]"
				style="top: {dropdownPosition.top}px; left: {dropdownPosition.left}px; width: {dropdownPosition.width}px;"
			>
				<ul
					id={listboxId}
					role="listbox"
					aria-labelledby={labelId}
					class="bg-gray-100 dark:bg-gray-900 list-none mt-4 z-[9999] rounded-md min-w-fit shadow-lg border border-gray-200 dark:border-gray-700/60 max-h-40 overflow-y-scroll transition-colors duration-200"
				>
					{#if allOptions.length}
						{#each allOptions as option, index}
							<li role="none">
								<button
									id="{listboxId}-option-{index}"
									role="option"
									aria-selected={value.includes(option)}
									class="w-full text-left bg-slate-100 dark:bg-gray-900 rounded-md text-gray-600 dark:text-gray-300 hover:bg-grayblue-dark dark:hover:bg-highlight-blue/40 hover:text-white py-2 px-2 cursor-pointer focus:bg-grayblue-dark dark:focus:bg-highlight-blue/40 focus:text-white focus:outline-none transition-colors duration-200"
									onclick={(e) => {
										e.preventDefault();
										e.stopPropagation();
										selectOption(option);
									}}
									onkeydown={(e) => handleOptionKeyDown(e, option)}
									onblur={handleBlur}
								>
									{option}
								</button>
							</li>
						{/each}
					{:else}
						<li
							role="none"
							class="w-full bg-slate-100 dark:bg-gray-900 text-gray-600 dark:text-gray-400 py-2 px-2 transition-colors duration-200"
						>
							No options available
						</li>
					{/if}
				</ul>
			</div>
		{/if}
		<!-- Selected items -->
		{#if value.length > 0}
			<div class="flex flex-row flex-wrap mt-4 gap-2 max-h-48 overflow-y-auto">
				{#each value as option}
					<button
						type="button"
						onclick={(e) => {
							e.preventDefault();
							removeSelectedOption(e);
						}}
						onkeypress={(e) => {
							e.preventDefault();
							removeSelectedOption(e);
						}}
						data-value={option}
						class="flex flex-row items-center bg-gray-100 dark:bg-gray-700 hover:bg-gray-200 dark:hover:bg-gray-600 px-2 py-1 rounded-md text-gray-900 dark:text-gray-300 text-sm transition-colors duration-200 flex-shrink-0 focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue"
						aria-label="Remove {option}"
						style="max-width: 280px;"
					>
						<span class="truncate block" style="max-width: 250px;">{option}</span>
						<img class="w-3.5 ml-1.5 pointer-events-none flex-shrink-0" src="/delete2.svg" alt="" />
					</button>
				{/each}
			</div>
		{/if}
	</div>
</div>
