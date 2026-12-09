<script>
	// A name cell with its tags (Anonymous, Training, Test). On phones the name
	// shows on up to two lines with the tags on a line of their own below, so a
	// long name never hides a tag. Without href the name is plain text.
	import TableCellLink from '$lib/components/table/TableCellLink.svelte';

	/** @type {{ href?: string, name?: string, children?: import('svelte').Snippet }} */
	let { href = '', name = '', children } = $props();
</script>

{#if href}
	<TableCellLink {href} title={name}>
		<span class="portal-name">{name}</span>{#if children}<span class="portal-tags">{@render children?.()}</span>{/if}
	</TableCellLink>
{:else}
	<td
		class="pl-4 pr-4 font-regular text-slate-600 dark:text-gray-200 text-ellipsis whitespace-nowrap overflow-hidden max-w-0 transition-colors duration-200"
		title={name}
	>
		<span class="block py-1 text-ellipsis whitespace-nowrap overflow-hidden"
			><span class="portal-name">{name || '-'}</span>{#if children}<span class="portal-tags"
					>{@render children?.()}</span
				>{/if}</span
		>
	</td>
{/if}

<style>
	.portal-tags {
		margin-left: 0.5rem;
	}
	.portal-tags :global(> * + *) {
		margin-left: 0.25rem;
	}
	@media (max-width: 639px) {
		.portal-name {
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
			white-space: normal;
			overflow: hidden;
			overflow-wrap: anywhere;
		}
		.portal-tags {
			display: flex;
			flex-wrap: wrap;
			gap: 0.25rem;
			margin: 0.25rem 0 0;
		}
		.portal-tags :global(> * + *) {
			margin-left: 0;
		}
	}
</style>
