// company portal policy helpers shared by the settings panel and the company
// portal tab. A null field is not set on its level and is taken from the level
// above: a company from the global policy, the global policy from the built in
// values below, which match the server.

export const PORTAL_POLICY_BUILTIN = {
	resultsDetail: 'aggregate',
	showUpcoming: true,
	// needs named results detail, so off with the built in aggregate
	showEventTimes: true,
	showEventClient: false,
	showTestCampaigns: false,
	campaignDetails: 'always',
	viewPrograms: true,
	viewRecipients: true,
	downloadReports: true,
	allowListing: true,
	// no network filters
	allowDenyIDs: []
};

// the fields the policy window edits. The portal switch and the login host
// are set per company on its access card and are never inherited
export const PORTAL_POLICY_FIELDS = [
	'resultsDetail',
	'showUpcoming',
	'showEventTimes',
	'showEventClient',
	'showTestCampaigns',
	'campaignDetails',
	'viewPrograms',
	'viewRecipients',
	'downloadReports',
	'allowListing',
	'allowDenyIDs'
];

export const PORTAL_CAMPAIGN_DETAILS_LABELS = {
	off: 'Off',
	afterClose: 'After close',
	always: 'Always'
};

export const PORTAL_RESULTS_DETAIL_LABELS = {
	aggregate: 'Aggregate',
	grouped: 'Grouped',
	named: 'Named'
};

// short labels for the status summaries
export const PORTAL_POLICY_LABELS = {
	resultsDetail: 'Results detail',
	showUpcoming: 'Upcoming',
	showEventTimes: 'Event times',
	showEventClient: 'IP and user agent',
	showTestCampaigns: 'Test campaigns',
	campaignDetails: 'Campaign details',
	viewPrograms: 'Programs',
	viewRecipients: 'Recipients and groups',
	downloadReports: 'Report PDFs',
	allowListing: 'Allow listing',
	allowDenyIDs: 'Network'
};

export const isSet = (v) => v !== null && v !== undefined;

// the stored row as an object with every field, null when not set
export const policyFields = (row) => {
	const out = {};
	for (const f of PORTAL_POLICY_FIELDS) {
		out[f] = isSet(row?.[f]) ? row[f] : null;
	}
	out.allowDenyIDs = Array.isArray(row?.allowDenyIDs) ? [...row.allowDenyIDs] : null;
	out.enabled = isSet(row?.enabled) ? row.enabled : null;
	out.domainID = row?.domainID ?? null;
	out.useSharedHost = isSet(row?.useSharedHost) ? row.useSharedHost : null;
	return out;
};

// the value a field takes when this level does not set it. On a company that
// is the global value, else the built in value.
export const inheritedValue = (field, globalRow, isGlobal) => {
	if (!isGlobal && isSet(globalRow?.[field])) {
		return globalRow[field];
	}
	return PORTAL_POLICY_BUILTIN[field];
};

// the effective values of a level, dependent fields narrowed like the server:
// event times need named results, IP and user agent need event times
export const effectivePolicy = (row, globalRow, isGlobal) => {
	const out = {};
	for (const f of PORTAL_POLICY_FIELDS) {
		out[f] = isSet(row?.[f]) ? row[f] : inheritedValue(f, globalRow, isGlobal);
	}
	if (out.resultsDetail !== 'named') {
		out.showEventTimes = false;
	}
	if (!out.showEventTimes) {
		out.showEventClient = false;
	}
	return out;
};

// a field value as text for the summaries. allowedByID maps a network
// filter id to its allowed flag, the type is left out when a list is not in it
export const valueText = (field, v, allowedByID = null) => {
	if (field === 'resultsDetail') {
		return PORTAL_RESULTS_DETAIL_LABELS[v] ?? v;
	}
	if (field === 'campaignDetails') {
		return PORTAL_CAMPAIGN_DETAILS_LABELS[v] ?? v;
	}
	if (field === 'allowDenyIDs') {
		if (!v?.length) return 'None';
		const count = v.length === 1 ? '1 filter' : `${v.length} filters`;
		const types = v.map((id) => allowedByID?.[id]);
		if (types.some((t) => typeof t !== 'boolean')) return count;
		return `${types.includes(false) ? 'Deny' : 'Allow'}, ${count}`;
	}
	return v ? 'Yes' : 'No';
};
