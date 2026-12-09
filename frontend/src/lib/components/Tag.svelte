<script>
	// a small label for what kind of thing something is (Test, Training,
	// Dynamic, SCIM, Allow), in the label voice of the sidebar headings and
	// buttons. A state uses StatusBadge instead: a dot and plain text.
	let {
		title = '',
		// lighter colors for the dark blue menus
		onDark = false,
		// color classes in place of the default gray, for tags whose color is data,
		// such as the colors a Bait Box registry gives its tags
		colors = '',
		// an inline style, for a tag with a custom color
		style = '',
		// truncate lets the tag shrink and end in an ellipsis where space is short
		truncate = false,
		class: cssClass = '',
		children
	} = $props();

	let palette = $derived(
		colors ||
			(onDark
				? 'bg-white/10 text-blue-100 dark:text-highlight-blue'
				: 'bg-grayblue-light text-slate-700 dark:bg-gray-700 dark:text-gray-200')
	);
</script>

<span
	class="inline-flex items-center gap-1 whitespace-nowrap rounded px-2 py-0.5 align-middle text-xs font-semibold uppercase leading-4 transition-colors duration-200 {truncate
		? 'min-w-0'
		: 'shrink-0'} {palette} {cssClass}"
	style={style || undefined}
	title={title || undefined}
>
	{#if truncate}
		<span class="truncate">{@render children?.()}</span>
	{:else}
		{@render children?.()}
	{/if}
</span>
