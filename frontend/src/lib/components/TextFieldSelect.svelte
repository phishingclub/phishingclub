<script>
	import { onDestroy, onMount, untrack } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';
	import { activeFormElement, activeFormElementSubscribe } from '$lib/store/activeFormElement';

	let {
		_id = Symbol(),
		id,
		bindTo = $bindable(),
		defaultValue = '',
		value = $bindable(),
		placeholder = 'Select...',
		required = false,
		options = [],
		toolTipText = '',
		optional = false,
		hidden = false,
		// skip rendering the label row entirely so the control takes no extra height.
		hideLabel = false,
		size = 'normal',
		inline = false,
		// marks the field as invalid with a red border
		error = false,
		disabled = false,
		// tooltip on the input, the shown value when empty
		inputTitle = '',
		// id of the help or error text that describes the field
		ariaDescribedBy = null,
		onSelect = (value) => {},
		// keep the open list inside the enclosing modal box instead of the screen, so a
		// field near the bottom of a short modal opens upward rather than hanging past
		// the modal edge and over its footer buttons.
		containInModal = false,
		children
	} = $props();
	if (bindTo === undefined) bindTo = null;
	// the field reads defaultValue once, when it is created
	// svelte-ignore state_referenced_locally
	if (value === undefined) value = defaultValue;

	// Ensure options is always an array
	let optionsArray = $derived(Array.isArray(options) ? options : Array.from(options));

	// helper to get display label for an option (supports both string and {value, label} objects)
	const getOptionLabel = (opt) => {
		if (opt && typeof opt === 'object' && 'label' in opt) {
			return opt.label;
		}
		return opt;
	};

	// helper to get value for an option (supports both string and {value, label} objects)
	const getOptionValue = (opt) => {
		if (opt && typeof opt === 'object' && 'value' in opt) {
			return opt.value;
		}
		return opt;
	};

	// get display label for current value
	const getDisplayLabel = (val) => {
		const found = optionsArray.find((opt) => getOptionValue(opt) === val);
		if (found) {
			return getOptionLabel(found);
		}
		return val;
	};

	let showDropdown = $state(false);
	let inputElement = $state.raw(null);
	let dropdownElement = $state.raw(null);
	let justSelected = false;
	let dropdownPosition = $state({ top: 0, left: 0, width: 0 });

	// Simple function to filter options based on input
	const filterOptions = (searchValue) => {
		if (!searchValue) {
			return [...optionsArray];
		}
		return optionsArray.filter((opt) => {
			const label = getOptionLabel(opt);
			return label && label.toLowerCase && label.toLowerCase().includes(searchValue.toLowerCase());
		});
	};

	// Track if user has typed (for filtering) vs just focused (show all)
	let hasTyped = $state(false);

	// Filtered options - show all on focus, filter only when typed
	let allOptions = $derived(hasTyped ? filterOptions(value) : [...optionsArray]);

	// Show dropdown when focused and there are options
	const handleFocus = () => {
		if (disabled) return;
		activeFormElement.set(id);
		// Don't open dropdown if we just selected something
		if (!justSelected) {
			showDropdown = true;
			hasTyped = false; // Reset typing flag to show all options
			updateDropdownPosition();
			positionDropdownAfterRender();
		}
		justSelected = false; // Reset the flag
	};

	// Handle input changes for filtering
	const handleInput = (e) => {
		value = e.target.value;
		showDropdown = true;
		hasTyped = true; // User has typed, enable filtering
		updateDropdownPosition();
		positionDropdownAfterRender();
	};

	// Select an option
	const selectOption = (option) => {
		value = getOptionValue(option);
		showDropdown = false;
		hasTyped = false; // Reset typing flag after selection
		justSelected = true; // Set flag to prevent dropdown reopening
		onSelect(value);
		// Focus the input field after selection without reopening dropdown
		setTimeout(() => {
			if (inputElement && !inputElement.disabled) {
				inputElement.focus();
			} else {
				// a field turned off by the selection takes no focus, so the
				// next click must open the list
				justSelected = false;
			}
		}, 0);
	};

	// Close dropdown
	const closeDropdown = () => {
		showDropdown = false;
		hasTyped = false; // Reset typing flag when closing
		// only clear activeFormElement if it was set by this component
		activeFormElement.update((current) => (current === id ? null : current));
	};

	// Position the fixed overlay dropdown, flipping it above the field when there is
	// not enough room below (for example the field sits low in a tall modal), so the
	// options never run off the bottom of the screen.
	const updateDropdownPosition = () => {
		if (!inputElement) return;
		const rect = inputElement.getBoundingClientRect();
		const gap = 6;
		// the rendered menu height once it exists, else the capped maximum (max-h-40).
		const menuHeight = dropdownElement?.offsetHeight || 160;
		let boundTop = 0;
		let boundBottom = window.innerHeight;
		if (containInModal) {
			const box = inputElement.closest('[aria-modal="true"] section');
			if (box) {
				const boxRect = box.getBoundingClientRect();
				boundTop = Math.max(boundTop, boxRect.top);
				boundBottom = Math.min(boundBottom, boxRect.bottom);
			}
		}
		const spaceBelow = boundBottom - rect.bottom;
		const spaceAbove = rect.top - boundTop;
		const dropUp = spaceBelow < menuHeight + gap && spaceAbove > spaceBelow;
		dropdownPosition = {
			top: dropUp ? Math.max(gap, rect.top - menuHeight - gap) : rect.bottom + gap,
			left: rect.left,
			width: rect.width
		};
	};
	// the menu renders after the flag flips, so recompute once it exists to use its real
	// height rather than the estimate above.
	const positionDropdownAfterRender = () => {
		requestAnimationFrame(updateDropdownPosition);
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
		if (!showDropdown) return;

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
	// follow the id, a keyed list can move this field to another index
	let comboboxId = $derived(id || `textfield-select-${_id.toString()}`);
	let listboxId = $derived(`${comboboxId}-listbox`);
	let labelId = $derived(`${comboboxId}-label`);

	// the label follows the value only, not later changes of the options
	let displayValue = $derived.by(() => {
		const current = value;
		return untrack(() => getDisplayLabel(current));
	});
	let hasValue = $derived(value && value !== '');
	let ariaExpanded = $derived(showDropdown);
</script>

<div
	class="flex justify-start textfield-select-container"
	class:py-2={!hideLabel}
	class:hidden
	class:flex-col={!inline}
	class:flex-row={inline}
	class:w-full={!inline && size !== 'small'}
	class:sm:w-auto={!inline && size === 'normal'}
>
	{#if !hideLabel}
		<label for={comboboxId} class="flex flex-col relative" class:pr-2={inline}>
			<FieldLabel id={labelId} {toolTipText} {optional}>{@render children?.()}</FieldLabel>
		</label>
	{/if}
	<div class="relative">
		<div
			class="flex items-center relative"
			class:w-28={size == 'small'}
			class:w-44={size == 'medium'}
			class:w-full={(size == 'normal' && !inline) || size == 'full'}
			class:sm:w-60={size == 'normal' && !inline}
			class:w-60={size == 'normal' && inline}
		>
			<input
				bind:this={inputElement}
				type="text"
				role="combobox"
				id={comboboxId}
				aria-labelledby={hideLabel ? undefined : labelId}
				aria-label={hideLabel ? placeholder : undefined}
				aria-expanded={ariaExpanded}
				aria-controls={listboxId}
				aria-autocomplete="list"
				aria-haspopup="listbox"
				aria-invalid={error ? 'true' : undefined}
				aria-describedby={ariaDescribedBy || undefined}
				value={showDropdown ? value : displayValue}
				title={inputTitle || displayValue}
				onfocus={handleFocus}
				onblur={handleBlur}
				oninput={handleInput}
				onkeydown={handleKeyDown}
				onclick={handleFocus}
				autocomplete="off"
				{disabled}
				style={optional && hasValue ? 'padding-right: 4rem;' : 'padding-right: 2.5rem;'}
				class="w-full relative rounded-md py-2 text-slate-800 dark:text-gray-300 border border-transparent focus:outline-none focus:ring-2 focus:border-cta-blue focus:ring-cta-blue/30 dark:focus:border-highlight-blue dark:focus:ring-highlight-blue/30 bg-grayblue-light dark:bg-gray-900/60 dark:border-gray-700 font-normal cursor-pointer focus:cursor-text disabled:opacity-50 disabled:cursor-not-allowed transition-colors duration-200 overflow-hidden text-ellipsis whitespace-nowrap {error
					? '!border-red-500 dark:!border-red-400'
					: ''}"
				class:pl-10={showDropdown}
				class:pl-3={!showDropdown}
				placeholder={!hasValue && !showDropdown ? placeholder : ''}
				{required}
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
			{#if optional === true && hasValue && !disabled}
				<button
					class="absolute right-8 z-10 hover:opacity-70 transition-opacity"
					type="button"
					aria-label="Clear selection"
					onclick={(e) => {
						e.stopPropagation();
						value = '';
						onSelect('');
						inputElement?.focus();
					}}
				>
					<img class="w-4" src="/remove-value.svg" alt="" />
				</button>
			{/if}
			<!-- Dropdown arrow -->
			<img
				class="absolute pointer-events-none w-4 right-3"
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
					class="bg-gray-100 dark:bg-gray-900 list-none z-[9999] rounded-md min-w-fit shadow-lg border border-gray-200 dark:border-gray-700/60 max-h-40 overflow-y-scroll transition-colors duration-200"
				>
					{#if allOptions.length}
						{#each allOptions as option, index}
							<li role="none">
								<button
									id="{listboxId}-option-{index}"
									role="option"
									aria-selected={value === getOptionValue(option)}
									class="w-full text-left bg-slate-100 dark:bg-gray-900 rounded-md text-gray-600 dark:text-gray-300 hover:bg-grayblue-dark dark:hover:bg-highlight-blue/40 hover:text-white py-2 px-2 cursor-pointer focus:bg-grayblue-dark dark:focus:bg-highlight-blue/40 focus:text-white focus:outline-none transition-colors duration-200"
									onclick={(e) => {
										e.preventDefault();
										e.stopPropagation();
										selectOption(option);
									}}
									onkeydown={(e) => handleOptionKeyDown(e, option)}
									onblur={handleBlur}
								>
									{getOptionLabel(option)}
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
	</div>
</div>
