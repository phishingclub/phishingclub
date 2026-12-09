<script>
	import Tag from './Tag.svelte';
	import { tagChipClass, tagChipStyle, tagColorOf } from '$lib/utils/tagColor.js';
	import { tagColors, loadTagColors } from '$lib/store/tagColors.js';
	import { onMount } from 'svelte';
	import {
		installedResources,
		loadInstalledResources,
		installedInfo
	} from '$lib/store/installedResources.js';

	// resourceType and resourceId identify the resource being viewed. variant
	// picks the layout: 'notice' is the quiet panel shown on edit forms, 'badge'
	// is the compact marker for a list row, 'tags' is the row of tags under the
	// name in a list row.
	let {
		resourceType,
		resourceId,
		variant = 'notice',
		// the tags an admin gave the resource, shown after the package tags in the
		// 'tags' variant, also on a resource that is not installed from a package
		ownTags = []
	} = $props();

	onMount(() => {
		loadInstalledResources();
		if (variant === 'tags') {
			loadTagColors();
		}
	});

	// info is the package entry for this resource, or null when it was not
	// installed from a package. It recomputes when the store fills.
	const info = $derived(installedInfo($installedResources, resourceType, resourceId));

	// a list row shows the first tags on one line and counts the rest, until
	// the count is clicked
	const TAGS_SHOWN = 2;
	let showAllTags = $state(false);
	// a row that now shows another resource starts folded
	$effect.pre(() => {
		resourceId;
		showAllTags = false;
	});
	const packageTagNames = $derived(new Set((info?.tags || []).map((t) => t.name)));
	const tags = $derived([
		...(info?.tags || []),
		...(ownTags || []).filter((name) => !packageTagNames.has(name)).map((name) => ({ name }))
	]);
	const moreTags = $derived(tags.slice(TAGS_SHOWN));
</script>

{#if variant === 'tags'}
	{#if tags.length}
		<span class="flex items-center gap-1 pb-1.5 {showAllTags ? 'flex-wrap' : ''}">
			{#each showAllTags ? tags : tags.slice(0, TAGS_SHOWN) as tag (tag.name)}
				{@const color = tagColorOf($tagColors, tag.name, tag.color)}
				<Tag
					truncate
					colors={tagChipClass(color)}
					style={tagChipStyle(color)}
					title={tag.name}>{tag.name}</Tag
				>
			{/each}
			{#if moreTags.length}
				<!-- plain text, so the control does not read as one more tag -->
				<button
					type="button"
					class="shrink-0 rounded px-1 text-xs font-semibold leading-5 text-slate-500 transition-colors duration-200 hover:text-cta-blue focus:outline-none focus-visible:ring-2 focus-visible:ring-cta-blue dark:text-gray-400 dark:hover:text-highlight-blue dark:focus-visible:ring-highlight-blue"
					aria-expanded={showAllTags}
					aria-label={showAllTags ? 'Show fewer tags' : `Show ${moreTags.length} more tags`}
					title={showAllTags ? 'Show fewer tags' : moreTags.map((t) => t.name).join(', ')}
					onclick={() => (showAllTags = !showAllTags)}
				>
					{showAllTags ? 'Less' : `+${moreTags.length}`}
				</button>
			{/if}
		</span>
	{/if}
{:else if info}
	{#if variant === 'badge'}
		<!-- a tag with the package icon -->
		<Tag class="ml-2" title={`Installed from ${info.packageId}`}>
			<svg class="h-3 w-3" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
				<path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z" />
				<polyline points="3.27 6.96 12 12.01 20.73 6.96" />
				<line x1="12" y1="22.08" x2="12" y2="12" />
			</svg>
			Installed
		</Tag>
	{:else}
		<!-- muted panel for in form messages. w-0 min-w-full makes it take the width
		of its container without adding to it, so long package names wrap instead of
		widening the modal. -->
		<div
			class="mt-4 mb-2 flex w-0 min-w-full items-start gap-2.5 rounded-md border border-gray-200 bg-grayblue-light px-3 py-2.5 dark:border-gray-700/60 dark:bg-gray-800/40"
		>
			<svg
				class="mt-0.5 h-4 w-4 shrink-0 text-cta-blue dark:text-highlight-blue"
				viewBox="0 0 24 24"
				fill="none"
				stroke="currentColor"
				stroke-width="2"
				stroke-linecap="round"
				stroke-linejoin="round"
				aria-hidden="true"
			>
				<path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z" />
				<polyline points="3.27 6.96 12 12.01 20.73 6.96" />
				<line x1="12" y1="22.08" x2="12" y2="12" />
			</svg>
			<p class="min-w-0 break-words text-sm leading-relaxed text-gray-600 dark:text-gray-300">
				Installed from <span class="font-semibold text-gray-800 dark:text-gray-100">{info.packageId}</span>. Edits here may be flagged as a conflict when the package is updated.
			</p>
		</div>
	{/if}
{/if}
