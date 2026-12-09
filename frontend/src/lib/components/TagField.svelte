<script module>
	let fieldCounter = 0;
</script>

<script>
	import { onMount, tick } from 'svelte';
	import FieldLabel from './form/FieldLabel.svelte';
	import Tag from './Tag.svelte';
	import TagColorPicker from './TagColorPicker.svelte';
	import { installedResources, installedInfo } from '$lib/store/installedResources.js';
	import { tagColors, loadTagColors, setTagColor } from '$lib/store/tagColors.js';
	import { addToast } from '$lib/store/toast';
	import { TAG_MAX_LENGTH, TAG_MAX_COUNT, normalizeTag, clipTag } from '$lib/utils/tagFilter.js';
	import {
		tagChipClass,
		tagChipStyle,
		tagColorOf,
		tagDotClass,
		tagDotStyle
	} from '$lib/utils/tagColor.js';

	// the tag field of a campaign template, email or page form. value holds the
	// tags an admin gave the entity. The tags of the Bait Box package the entity
	// was installed from show under the field: their color can be set, they
	// cannot be removed. A color belongs to the tag name, so it is stored at
	// once and shows on every entity with that tag.
	let {
		/** @type {string[]} */
		value = $bindable(),
		// tag names to suggest while typing
		/** @type {string[]} */
		options = [],
		resourceType,
		// the id of the entity being edited, empty while creating
		resourceId = null,
		// narrow keeps the field as wide as the other fields of a form section
		// while the package tags use the whole row
		narrow = false,
		// disabled shows the field without letting the tags change, used while the
		// tags of the entity are not read
		disabled = false
	} = $props();
	if (value === undefined) value = [];

	const inputId = `tag-field-${++fieldCounter}`;
	const labelId = `${inputId}-label`;
	const listboxId = `${inputId}-listbox`;

	onMount(() => {
		loadTagColors();
	});

	let info = $derived(installedInfo($installedResources, resourceType, resourceId));
	let packageTags = $derived(info?.tags || []);
	let packageTagNames = $derived(new Set(packageTags.map((t) => t.name)));
	// a tag the package already gives is not kept a second time
	let tags = $derived((value || []).filter((name) => !packageTagNames.has(name)));
	let isFull = $derived(tags.length >= TAG_MAX_COUNT);

	let box = $state.raw();
	let input = $state.raw();
	let draft = $state('');
	let isOpen = $state(false);
	let activeIndex = $state(-1);
	let listStyle = $state('');

	let query = $derived(normalizeTag(draft));
	// tags that hold the typed text and are not on the entity yet, the ones
	// that start with it first
	let suggestions = $derived(
		isFull
			? []
			: (options || [])
					.filter((name) => !tags.includes(name) && !packageTagNames.has(name))
					.filter((name) => !query || name.includes(query))
					.sort((a, b) => {
						const rank = (name) => (query && name.startsWith(query) ? 0 : 1);
						return rank(a) - rank(b) || a.localeCompare(b);
					})
	);
	let showList = $derived(isOpen && suggestions.length > 0);

	const positionList = () => {
		if (!box) return;
		const r = box.getBoundingClientRect();
		listStyle = `left: ${r.left}px; top: ${r.bottom + 4}px; width: ${r.width}px;`;
	};
	const openList = async () => {
		isOpen = true;
		activeIndex = -1;
		await tick();
		positionList();
	};
	const closeList = () => {
		isOpen = false;
		activeIndex = -1;
	};

	// addTags adds each text as a tag, skipping the ones already there and
	// stopping at the most tags an entity can have
	const addTags = (texts) => {
		draft = '';
		if (disabled) return;
		const next = [...tags];
		for (const text of texts) {
			const name = clipTag(normalizeTag(text));
			if (!name || next.includes(name) || packageTagNames.has(name)) continue;
			if (next.length >= TAG_MAX_COUNT) break;
			next.push(name);
		}
		if (next.length !== tags.length) {
			value = next;
		}
	};
	const addTag = (text) => addTags([text]);
	const removeTag = async (name) => {
		value = tags.filter((t) => t !== name);
		// the text field may only come back with this removal
		await tick();
		input?.focus();
	};

	const onKeyDown = (e) => {
		if (e.key === 'ArrowDown' && suggestions.length) {
			e.preventDefault();
			if (!isOpen) {
				openList();
				return;
			}
			activeIndex = (activeIndex + 1) % suggestions.length;
		} else if (e.key === 'ArrowUp' && showList) {
			e.preventDefault();
			activeIndex = (activeIndex - 1 + suggestions.length) % suggestions.length;
		} else if (e.key === 'Escape') {
			// the first Escape closes the list or clears the typed text, the modal
			// only gets the key when there is nothing left to undo here
			if (showList || draft) {
				e.preventDefault();
				e.stopPropagation();
				if (showList) {
					closeList();
				} else {
					draft = '';
				}
			}
		} else if (e.key === 'Enter' || e.key === ',') {
			// Enter never sends the form from this field
			e.preventDefault();
			if (e.key === 'Enter' && showList && activeIndex >= 0) {
				addTag(suggestions[activeIndex]);
			} else {
				addTag(draft);
			}
			activeIndex = -1;
		} else if (e.key === 'Backspace' && !draft && tags.length && !disabled) {
			value = tags.slice(0, -1);
		}
	};
	// pasted text with commas becomes one tag per part, the last part stays
	// in the field
	const onInput = () => {
		if (draft.includes(',')) {
			const parts = draft.split(',');
			const rest = parts.pop();
			addTags(parts);
			draft = rest;
		}
		if (!isOpen) {
			openList();
		} else {
			activeIndex = -1;
			positionList();
		}
	};
	// typed text becomes a tag when the field is left, so it is not lost on save
	// an empty field has nothing to add, and the blur of a removed field must not read derived values
	const onBlur = () => {
		if (draft) addTag(draft);
		closeList();
	};
	// the save shortcut of a form does not leave the field, so the typed text
	// becomes a tag before the form reads the tags
	const onWindowKeyDown = (e) => {
		if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's' && draft) {
			addTag(draft);
		}
	};

	// the color popover: the tag it is open for and the chip it hangs under
	let colorTag = $state('');
	let colorAnchor = $state.raw(null);
	const toggleColor = (name, e) => {
		if (colorTag === name) {
			colorTag = '';
			return;
		}
		colorAnchor = e.currentTarget;
		colorTag = name;
	};
	const colorOf = (picked, name) =>
		tagColorOf(picked, name, packageTags.find((t) => t.name === name)?.color);
	const pickColor = async (name, color) => {
		const res = await setTagColor(name, color);
		if (!res.success) {
			addToast(`Failed to save the tag color: ${res.error}`, 'Error');
		}
	};

	// a tag without a color is white inside the field, the usual gray of a tag
	// is the color of the field itself
	const chipNeutral = 'bg-white text-slate-700 dark:bg-gray-700 dark:text-gray-200';
	const chipButton =
		'inline-flex items-center gap-1.5 rounded-sm uppercase focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue focus-visible:ring-offset-1 dark:focus-visible:ring-highlight-blue dark:focus-visible:ring-offset-gray-800';
</script>

<svelte:window
	onkeydowncapture={onWindowKeyDown}
	onscrollcapture={() => showList && positionList()}
	onresize={() => showList && positionList()}
/>

<div class="flex w-full flex-col py-2">
	<label for={inputId} class="flex flex-col">
		<FieldLabel
			id={labelId}
			optional
			toolTipText="Tags group content and filter the list. Click a tag to set its color."
			>Tags</FieldLabel
		>
	</label>
	<!-- the click on the empty part of the box goes to the text field -->
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div
		bind:this={box}
		class="flex min-h-[2.625rem] w-full {narrow
			? 'md:max-w-xs'
			: ''} cursor-text flex-wrap items-center gap-1.5 rounded-md border border-transparent bg-grayblue-light px-2 py-1.5 transition-colors duration-200 focus-within:border-cta-blue focus-within:ring-2 focus-within:ring-cta-blue/30 dark:border-gray-700 dark:bg-gray-900/60 dark:focus-within:border-highlight-blue dark:focus-within:ring-highlight-blue/30"
		onclick={(e) => {
			if (e.target === box) input?.focus();
		}}
	>
		{#each tags as name (name)}
			{@const color = colorOf($tagColors, name)}
			<Tag
				colors={color ? tagChipClass(color) : chipNeutral}
				style={tagChipStyle(color)}
				class="max-w-full !gap-1.5"
			>
				<button
					type="button"
					class="{chipButton} min-w-0"
					title="Set the color"
					aria-label={`Set the color of ${name}`}
					aria-haspopup="dialog"
					aria-expanded={colorTag === name}
					onclick={(e) => toggleColor(name, e)}
				>
					<span
						class="h-2 w-2 shrink-0 rounded-full {tagDotClass(color)}"
						style={tagDotStyle(color) || undefined}
					></span>
					<span class="truncate">{name}</span>
				</button>
				<button
					type="button"
					class="-mr-1 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-sm opacity-60 transition-opacity duration-200 hover:opacity-100 focus:outline-none focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-cta-blue dark:focus-visible:ring-highlight-blue"
					title="Remove"
					aria-label={`Remove ${name}`}
					{disabled}
					onclick={() => removeTag(name)}
				>
					<svg
						class="h-2.5 w-2.5"
						viewBox="0 0 10 10"
						fill="none"
						stroke="currentColor"
						stroke-width="1.75"
						stroke-linecap="round"
						aria-hidden="true"
					>
						<path d="M1.5 1.5l7 7M8.5 1.5l-7 7" />
					</svg>
				</button>
			</Tag>
		{/each}
		{#if disabled}
			<span class="pl-1 text-sm text-slate-500 dark:text-gray-400">Loading tags</span>
		{:else if !isFull}
			<input
				bind:this={input}
				bind:value={draft}
				id={inputId}
				type="text"
				role="combobox"
				aria-labelledby={labelId}
				aria-expanded={showList}
				aria-controls={listboxId}
				aria-autocomplete="list"
				aria-activedescendant={showList && activeIndex >= 0
					? `${listboxId}-option-${activeIndex}`
					: undefined}
				autocomplete="off"
				maxlength={TAG_MAX_LENGTH}
				placeholder={tags.length ? '' : 'Add a tag'}
				class="min-w-[4rem] flex-1 border-0 bg-transparent p-0 py-0.5 pl-1 font-normal text-slate-800 focus:outline-none focus:ring-0 dark:bg-transparent dark:text-gray-300"
				onfocus={openList}
				onclick={() => !isOpen && openList()}
				onblur={onBlur}
				oninput={onInput}
				onkeydown={onKeyDown}
			/>
		{:else}
			<span class="pl-1 text-sm text-slate-500 dark:text-gray-400">
				At most {TAG_MAX_COUNT} tags
			</span>
		{/if}
	</div>

	{#if showList}
		<ul
			id={listboxId}
			role="listbox"
			aria-labelledby={labelId}
			class="fixed z-[9999] max-h-40 list-none overflow-y-auto rounded-md border border-gray-200 bg-gray-100 shadow-lg transition-colors duration-200 dark:border-gray-700/60 dark:bg-gray-900"
			style={listStyle}
		>
			{#each suggestions as name, index (name)}
				{@const color = colorOf($tagColors, name)}
				<!-- mousedown is stopped so the text field keeps the focus and the
				typed text is not added as a tag before the option is -->
				<li
					id="{listboxId}-option-{index}"
					role="option"
					aria-selected={index === activeIndex}
					class="flex w-full cursor-pointer items-center gap-2 px-3 py-2 text-left transition-colors duration-200 {index ===
					activeIndex
						? 'bg-grayblue-dark text-white dark:bg-highlight-blue/40'
						: 'text-gray-600 hover:bg-grayblue-dark hover:text-white dark:text-gray-300 dark:hover:bg-highlight-blue/40'}"
					onmousedown={(e) => {
						e.preventDefault();
						addTag(name);
					}}
				>
					<span
						class="h-2 w-2 shrink-0 rounded-full {tagDotClass(color)}"
						style={tagDotStyle(color) || undefined}
					></span>
					<span class="truncate">{name}</span>
				</li>
			{/each}
		</ul>
	{/if}

	{#if packageTags.length}
		<div class="mt-2 flex flex-wrap items-center gap-1.5">
			<span class="text-xs text-slate-600 dark:text-gray-400">From the package:</span>
			{#each packageTags as tag (tag.name)}
				{@const color = colorOf($tagColors, tag.name)}
				<Tag colors={tagChipClass(color)} style={tagChipStyle(color)} class="!gap-1.5">
					<button
						type="button"
						class={chipButton}
						title="Set the color"
						aria-label={`Set the color of ${tag.name}`}
						aria-haspopup="dialog"
						aria-expanded={colorTag === tag.name}
						onclick={(e) => toggleColor(tag.name, e)}
					>
						<span
							class="h-2 w-2 shrink-0 rounded-full {tagDotClass(color)}"
							style={tagDotStyle(color) || undefined}
						></span>
						{tag.name}
					</button>
				</Tag>
			{/each}
		</div>
	{/if}

	{#if colorTag}
		{#key colorTag}
			<TagColorPicker
				anchor={colorAnchor}
				tag={colorTag}
				value={colorOf($tagColors, colorTag)}
				onpick={(color) => pickColor(colorTag, color)}
				onclose={() => {
					colorTag = '';
					colorAnchor?.focus?.({ preventScroll: true });
				}}
			/>
		{/key}
	{/if}
</div>
