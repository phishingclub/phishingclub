import { goto } from '$app/navigation';
import { api } from '$lib/api/apiProxy';
import { addToast } from '$lib/store/toast';

// the tag filter of a list lives in the url as ?tag=

// readTagFilter returns the tag in the url, or '' when the list is not filtered.
export const readTagFilter = () => new URL(window.location.href).searchParams.get('tag') || '';

// writeTagFilter puts the tag in the url, or removes it when empty, and goes
// back to the first page in the same step.
export const writeTagFilter = async (tag) => {
	const url = new URL(window.location.href);
	if (tag) {
		url.searchParams.set('tag', tag);
	} else {
		url.searchParams.delete('tag');
	}
	url.searchParams.set('page', '1');
	await goto(`?${url.searchParams.toString()}`, {
		replaceState: true,
		keepFocus: true,
		noScroll: true
	});
};

// the longest tag in bytes, the same as a Bait Box allows
export const TAG_MAX_LENGTH = 32;
// the most tags an admin can give one entity
export const TAG_MAX_COUNT = 20;

// normalizeTag gives a typed tag the one spelling tags are stored in
export const normalizeTag = (text) => (text || '').trim().toLowerCase();

// clipTag cuts a tag to the longest stored length. The length counts bytes,
// so a letter outside ASCII takes more than one.
export const clipTag = (text) => {
	const encoder = new TextEncoder();
	let out = '';
	let size = 0;
	for (const char of text || '') {
		size += encoder.encode(char).length;
		if (size > TAG_MAX_LENGTH) break;
		out += char;
	}
	return out.trim();
};

// loadOwnTags returns the tags admins gave the rows of a list, by row id, and
// the tags in use on the whole list in the company context. A failed load
// gives empty values, so the list still shows.
export const loadOwnTags = async (resourceType, rows, companyID) => {
	const ids = (rows || []).map((row) => row.id).filter(Boolean);
	try {
		const [tags, names] = await Promise.all([
			ids.length ? api.resourceTag.get(resourceType, ids) : null,
			api.resourceTag.names(resourceType, companyID)
		]);
		return {
			tags: (tags?.success && tags.data?.tags) || {},
			names: (names.success && names.data?.names) || []
		};
	} catch (e) {
		console.error('failed to load tags', e);
		return { tags: {}, names: [] };
	}
};

// loadTagsOf returns the tags an admin gave one entity, or null when they
// could not be read
export const loadTagsOf = async (resourceType, id) => {
	try {
		const res = await api.resourceTag.get(resourceType, [id]);
		return res.success ? res.data?.tags?.[id] || [] : null;
	} catch (e) {
		console.error('failed to load tags', e);
		return null;
	}
};

// newFormTagLoader loads the tags of the entity a form edits. load returns
// the tags, or null when a newer load or a reset came meanwhile or the read
// failed. A form must not save its tags after a null, since it does not know
// the tags the entity has.
export const newFormTagLoader = (resourceType) => {
	let seq = 0;
	return {
		reset: () => {
			seq++;
		},
		load: async (id) => {
			const mine = ++seq;
			const tags = await loadTagsOf(resourceType, id);
			if (mine !== seq) return null;
			if (tags === null) {
				addToast('Failed to load the tags, they are left as they are', 'Error');
			}
			return tags;
		}
	};
};

// saveOwnTags stores the tags of one entity and tells the user when it fails.
// The entity itself is already saved at that point.
export const saveOwnTags = async (resourceType, id, tags) => {
	const res = await api.resourceTag.set(resourceType, id, tags || []);
	if (!res.success) {
		addToast(`Failed to save the tags: ${res.error}`, 'Error');
	}
	return res.success;
};

// mergeTagOptions adds the tags admins gave to the options of the package
// tags, sorted by name. current is the tag the list is filtered by: it stays
// an option when nothing carries it, so the filter shows what it is set to.
export const mergeTagOptions = (options, names, current = '') => {
	const all = new Set([...(options || []).map((o) => o.value), ...(names || [])]);
	if (current) {
		all.add(current);
	}
	return [...all].sort((a, b) => a.localeCompare(b)).map((name) => ({ value: name, label: name }));
};
