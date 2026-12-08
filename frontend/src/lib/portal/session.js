// The signed in company admin and the resolved policy, from the session route.
import { writable } from 'svelte/store';
import { portalApi, isPortalUnavailable } from '$lib/api/portalApi.js';

const emptyPolicy = () => ({
	resultsDetail: 'aggregate',
	showUpcoming: false,
	showEventTimes: false,
	showEventClient: false,
	viewPrograms: false,
	viewRecipients: false,
	downloadReports: false,
	campaignDetails: 'off',
	allowListing: false
});

// status: loading, signedIn, signedOut, unavailable or error (a failed check
// that may pass on a retry, for example while the server restarts)
export const portalSession = writable({
	status: 'loading',
	user: null,
	company: null,
	policy: emptyPolicy()
});

/** loads the session; any unknown policy field stays off */
export const loadPortalSession = async () => {
	let res;
	try {
		// the public state route tells signed out apart without a 401
		res = await portalApi.session.state();
		if (res.success && res.data?.signedIn === true) {
			res = await portalApi.session.get();
		} else if (res.success) {
			portalSession.set({ status: 'signedOut', user: null, company: null, policy: emptyPolicy() });
			return 'signedOut';
		}
	} catch (e) {
		console.error('failed to check the portal session', e);
		portalSession.set({ status: 'error', user: null, company: null, policy: emptyPolicy() });
		return 'error';
	}
	if (res.success && res.data) {
		const p = res.data.policy || {};
		const base = emptyPolicy();
		const policy = {
			resultsDetail: ['aggregate', 'grouped', 'named'].includes(p.resultsDetail)
				? p.resultsDetail
				: base.resultsDetail,
			showUpcoming: p.showUpcoming === true,
			showEventTimes: p.showEventTimes === true,
			showEventClient: p.showEventClient === true,
			viewPrograms: p.viewPrograms === true,
			viewRecipients: p.viewRecipients === true,
			downloadReports: p.downloadReports === true,
			allowListing: p.allowListing === true,
			campaignDetails: ['off', 'afterClose', 'always'].includes(p.campaignDetails)
				? p.campaignDetails
				: base.campaignDetails
		};
		portalSession.set({
			status: 'signedIn',
			user: res.data.user || {},
			company: res.data.company || {},
			policy
		});
		return 'signedIn';
	}
	// only a 401 means signed out, any other failure keeps the person on the page
	let status = 'error';
	if (res.statusCode === 401) {
		status = 'signedOut';
	} else if (res.statusCode === 404 && isPortalUnavailable(res)) {
		status = 'unavailable';
	}
	portalSession.set({ status, user: null, company: null, policy: emptyPolicy() });
	return status;
};

export const clearPortalSession = () => {
	portalSession.set({ status: 'signedOut', user: null, company: null, policy: emptyPolicy() });
};

/** true when the policy shows results per group */
export const showsGroups = (policy) =>
	policy?.resultsDetail === 'grouped' || policy?.resultsDetail === 'named';

/** true when the policy shows results per person */
export const showsNamed = (policy) => policy?.resultsDetail === 'named';
