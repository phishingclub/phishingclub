import { writable } from 'svelte/store';
import { api } from '$lib/api/apiProxy';
import { AppStateService } from '$lib/service/appState';

// tagColors holds the color an admin picked for a tag, by tag name. It stays
// empty until loadTagColors runs and when the fetch fails, so a tag then shows
// the color of its Bait Box or none.
export const tagColors = writable({});

let loaded = false;
let inFlight = null;
// generation increases on every reset, so a fetch started before a reset does
// not write its result afterwards.
let generation = 0;

const fetchTagColors = async () => {
	const gen = generation;
	try {
		const res = await api.tagColor.get();
		if (gen === generation && res.success) {
			tagColors.set(res.data?.colors || {});
		}
	} catch (e) {
		console.error('failed to load tag colors', e);
	} finally {
		if (gen === generation) {
			loaded = true;
			inFlight = null;
		}
	}
};

// loadTagColors loads the colors once. Repeated calls reuse the loaded map and
// the request in flight.
export const loadTagColors = async () => {
	if (loaded) {
		return;
	}
	if (!inFlight) {
		inFlight = fetchTagColors();
	}
	return inFlight;
};

// setTagColor stores the color of a tag and shows it at once. An empty color
// removes it. A failed save puts the old color back and returns the error.
export const setTagColor = async (tag, color) => {
	let previous = '';
	// a tag can have any name, also one every object has, so the map is read
	// and built by its own entries only
	const withColor = (map, value) => {
		const entries = Object.entries(map).filter(([name]) => name !== tag);
		if (value) {
			entries.push([tag, value]);
		}
		return Object.fromEntries(entries);
	};
	tagColors.update((map) => {
		previous = Object.prototype.hasOwnProperty.call(map, tag) ? map[tag] : '';
		return withColor(map, color);
	});
	const res = await api.tagColor.set(tag, color);
	if (!res.success) {
		tagColors.update((map) => withColor(map, previous));
	}
	return res;
};

// the colors belong to one session: forget them when the login changes
let sessionKey = null;
AppStateService.instance.subscribe((state) => {
	const key = `${state?.loginStatus}:${state?.user?.username ?? ''}`;
	if (sessionKey !== null && key !== sessionKey) {
		generation++;
		loaded = false;
		inFlight = null;
		tagColors.set({});
	}
	sessionKey = key;
});
