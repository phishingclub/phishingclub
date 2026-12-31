import {
	getJSON,
	postJSON,
	postMultipart,
	patchJSON,
	deleteJSON,
	deleteReq,
	newResponse,
	putJSON,
	downloadFile
} from './client.js';
/**
 * Represents the response object returned by the API functions.
 * @typedef {Object} ApiResponse
 * @property {boolean} success - Indicates whether the request was successful.
 * @property {number} statusCode - The status code of the response.
 * @property {string} error - The error message, if any.
 * @property {any} data - The data returned by the request.
 */

/**
 * @typedef {object} APISenderHeader
 * @property {string} [id]
 * @property {string} key
 * @property {string} value
 * @property {boolean} isRequestHeader
 * @property {string} [apiSenderID]
 */

/**
 * ImportRecipient is a recipient as a CSV import row holds it. Every field
 * but the email is a string or null.
 *
 * @typedef {object} ImportRecipient
 * @property {string} email
 * @property {string|null} phone
 * @property {string|null} extraIdentifier
 * @property {string|null} firstName
 * @property {string|null} lastName
 * @property {string|null} position
 * @property {string|null} department
 * @property {string|null} city
 * @property {string|null} country
 * @property {string|null} misc
 * @property {string|null} language
 */

/**
 * TableURLParams is a type that represents the query parameters for a table.
 *
 * @typedef {object} TableURLParams
 * @property {number} [currentPage]
 * @property {number} [perPage]
 * @property {string} [sortBy]
 * @property {string} [sortOrder]
 * @property {string} [search]
 */

/**
 * Calculates the offset for the specified page and per page count.
 *
 * @param {number} currentPage
 * @param {number} perPage
 * @returns {number}
 */
const getOffset = (currentPage, perPage) => {
	return (currentPage - 1) * perPage;
};

const appendQuery = (query) => {
	if (!query) {
		// callers put the company query after this one and it starts with &, so
		// something must come first. The backend ignores a parameter named _
		return '_';
	}

	// extract only the state properties we need, avoiding methods and internal properties
	// handle both tableURLParams objects and plain objects safely
	const currentPage = query.currentPage || query.page || 1;
	const perPage = query.perPage || 10;
	const sortBy = query.sortBy || '';
	const sortOrder = query.sortOrder || '';
	const search = query.search || '';
	const includeTest = query.includeTest;

	const offset = getOffset(currentPage, perPage);

	let urlQuery = `offset=${offset}&limit=${perPage}`;
	if (sortBy) {
		//  normalize the sortby field by lowercasing and replacing spacing with underscores
		const normalizedSortBy = sortBy.toLowerCase().replace(/\s+/g, '_');
		urlQuery += `&sortBy=${encodeURIComponent(normalizedSortBy)}`;
	}
	if (sortOrder) {
		urlQuery += `&sortOrder=${encodeURIComponent(sortOrder)}`;
	} else {
		urlQuery += `&sortOrder=asc`;
	}
	if (search) {
		urlQuery += `&search=${encodeURIComponent(search)}`;
	}
	if (includeTest === true) {
		urlQuery += `&includeTest=true`;
	} else if (includeTest === false) {
		urlQuery += `&includeTest=false`;
	}

	return urlQuery;
};
/**
 * API is for interacting with the backend API.
 * Use API.instance to get a singleton instance of the API class.
 */
export class API {
	/**
	 * @param {API|null} _instance
	 */
	static #_instance = null;

	/**
	 * instance is the singleton instance of the API class.
	 *
	 * @returns {API}
	 */
	static get instance() {
		if (!API.#_instance) {
			API.#_instance = new API();
		}
		return API.#_instance;
	}

	/**
	 * The base URL or PATH of the API.
	 *
	 * @type {string}
	 */
	#_url;

	/**
	 * The version of the API.
	 *
	 * @type {string}
	 */
	#_version;

	/**
	 * Creates a new API instance.
	 *
	 * @param {string} url
	 */
	constructor(url = '/api', version = '/v1') {
		this.#_version = version;
		this.#_url = url;
	}

	/**
	 * Constructs the full URL for the specified path.
	 *
	 * @param {string} path
	 * @returns {string}
	 */
	getPath(path) {
		return `${this.#_url}${this.#_version}${path}`;
	}

	/**
	 * builds a query arg for the company ID to
	 * be appended to the path or a empty string if the companyID is not provided.
	 */
	appendCompanyQuery(companyID) {
		if (!companyID) {
			return '';
		}
		return `&${this.companyQuery(companyID)}`;
	}

	companyQuery(companyID) {
		if (!companyID) {
			return '';
		}
		return `companyID=${companyID}`;
	}

	/**
	 * builds a query arg for the type ID to
	 * be appended to the path or a empty string if the typeID is not provided.
	 */
	appendTypeQuery(typeID) {
		if (!typeID) {
			return '';
		}
		return `&typeID=${typeID}`;
	}

	/**
	 * application is the API for application related operations.
	 */
	application = {
		/**
		 * Feature flags - get the features the application is build with
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		features: async () => {
			return await getJSON(this.getPath('/features'));
		},

		/**
		 * Install the application.
		 *
		 * @param {string} username
		 * @param {string} userFullname
		 * @param {string} newPassword
		 * @returns {Promise<ApiResponse>}
		 */
		install: async (username, userFullname, newPassword) => {
			return await postJSON(this.getPath(`/install`), {
				username,
				userFullname,
				newPassword
			});
		},

		/**
		 * Health check endpoint
		 * @returns {Promise<boolean>}
		 */
		health: async () => {
			const res = await fetch(this.getPath('/healthz'), {
				method: 'GET'
			});
			return res.status === 200;
		},

		/**
		 * Check if update is available (cached)
		 * @returns {Promise<ApiResponse>}
		 */
		isUpdateAvailableCached: async () => {
			return await getJSON(this.getPath(`/update/available/cached`));
		},

		/**
		 * Check if update is available (manual check)
		 * @returns {Promise<ApiResponse>}
		 */
		isUpdateAvailable: async () => {
			return await getJSON(this.getPath(`/update/available`));
		},

		/**
		 * Get update details
		 * @returns {Promise<ApiResponse>}
		 */
		getUpdateDetails: async () => {
			return await getJSON(this.getPath(`/update`));
		},
		/**
		 * Performs an update
		 * @returns {Promise<ApiResponse>}
		 */
		runUpdate: async () => {
			return await postJSON(this.getPath(`/update`));
		},

		/**
		 * Create a backup
		 * @returns {Promise<ApiResponse>}
		 */
		createBackup: async () => {
			return await postJSON(this.getPath(`/backup/create`));
		},

		/**
		 * List available backups
		 * @returns {Promise<ApiResponse>}
		 */
		listBackups: async () => {
			return await getJSON(this.getPath(`/backup/list`));
		},

		/**
		 * Delete all backup files
		 * @returns {Promise<ApiResponse>}
		 */
		clearBackups: async () => {
			return await deleteJSON(this.getPath(`/backup/clear`));
		},

		/**
		 * Download a backup file
		 * @param {string} filename - name of the backup file
		 * @returns {Promise<Blob>}
		 */
		downloadBackup: async (filename) => {
			const response = await fetch(
				this.getPath(`/backup/download/${encodeURIComponent(filename)}`),
				{
					method: 'GET',
					credentials: 'same-origin'
				}
			);

			if (!response.ok) {
				throw new Error(`Failed to download backup: ${response.statusText}`);
			}

			return await response.blob();
		},

		/**
		 * Install example templates from GitHub during setup
		 * @returns {Promise<ApiResponse>}
		 */
		installTemplates: async () => {
			return await postJSON(this.getPath(`/install/templates`));
		}
	};

	/**
	 * asset is the API for asset (static files) related operations.
	 */
	asset = {
		/**
		 * Get assets for a domain.
		 *
		 * @param {string} domain
		 * @param {string|null} companyID
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getByDomain: async (domain, companyID, options) => {
			return await getJSON(
				this.getPath(
					`/asset/domain/${domain}?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get asset by id
		 *
		 * @param {string}  id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/asset/${id}`));
		},

		/**
		 * Get asset by id in base64 with mime type
		 *
		 * @param {string} domain
		 * @param {string} path
		 * @returns {Promise<ApiResponse>}
		 */
		getRaw: async (domain, path) => {
			return await getJSON(this.getPath(`/asset/view/domain/${domain}/${path}`));
		},

		/**
		 * Get all assets for a domain using pagination.
		 *
		 * @param {*} data  form data
		 * @returns {Promise<ApiResponse>}
		 */
		upload: async (data) => {
			// content-type is set automatically by the browser
			return await postMultipart(this.getPath(`/asset`), data);
		},

		/**
		 * Update an asset
		 *
		 * @param {string} id
		 * @param {string} name
		 * @param {string} description
		 * @param {string} contentType empty uses the type from the file extension
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, name, description, contentType) => {
			return await patchJSON(this.getPath(`/asset/${id}`), {
				name: name,
				description: description,
				contentType: contentType
			});
		},

		/**
		 * Add a response header to an asset
		 *
		 * @param {string} assetID
		 * @param {string} key
		 * @param {string} value
		 * @returns {Promise<ApiResponse>}
		 */
		addHeader: async (assetID, key, value) => {
			return await patchJSON(this.getPath(`/asset/${assetID}/header`), {
				key: key,
				value: value
			});
		},

		/**
		 * Delete a response header from an asset
		 *
		 * @param {string} assetID
		 * @param {string} headerID
		 * @returns {Promise<ApiResponse>}
		 */
		deleteHeader: async (assetID, headerID) => {
			return await deleteJSON(this.getPath(`/asset/${assetID}/header/${headerID}`));
		},

		/**
		 * Replace the allow / deny lists of an asset. An empty list removes all lists.
		 *
		 * @param {string} assetID
		 * @param {string[]} allowDenyIDs
		 * @returns {Promise<ApiResponse>}
		 */
		setAllowDeny: async (assetID, allowDenyIDs) => {
			return await putJSON(this.getPath(`/asset/${assetID}/allow-deny`), {
				allowDenyIDs: allowDenyIDs
			});
		},

		/**
		 * Get an asset's content in base64 and whether it is editable as text
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getContent: async (id) => {
			return await getJSON(this.getPath(`/asset/${id}/content`));
		},

		/**
		 * Save an asset's text content
		 *
		 * @param {string} id
		 * @param {string} content
		 * @returns {Promise<ApiResponse>}
		 */
		saveContent: async (id, content) => {
			return await putJSON(this.getPath(`/asset/${id}/content`), {
				content: content
			});
		},

		/**
		 * Rename or move an asset to a new path within its context
		 *
		 * @param {string} id
		 * @param {string} path
		 * @returns {Promise<ApiResponse>}
		 */
		move: async (id, path) => {
			return await patchJSON(this.getPath(`/asset/${id}/move`), {
				path: path
			});
		},

		/**
		 * Replace an asset's file with an uploaded file
		 *
		 * @param {string} id
		 * @param {FormData} data  form data with a 'file' field
		 * @returns {Promise<ApiResponse>}
		 */
		replaceFile: async (id, data) => {
			return await postMultipart(this.getPath(`/asset/${id}/file`), data);
		},

		/**
		 * Get all assets for a domain using pagination.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/asset/${id}`));
		}
	};

	/**
	 * atttachment is the API for attachment related operations.
	 * @type {Object}
	 */
	attachment = {
		/**
		 * Get attachments.
		 *
		 * @param {string|null} companyID   can be null for global context
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getByContext: async (companyID, options) => {
			return await getJSON(
				this.getPath(`/attachment?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get an attachment by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/attachment/${id}`));
		},

		/**
		 * Get the content and mime type of an attachment by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getContentByID: async (id) => {
			return await getJSON(this.getPath(`/attachment/${id}/content`));
		},

		/**
		 *
		 * @param {object} attachment
		 * @param {string} attachment.id
		 * @param {string} attachment.name
		 * @param {string} attachment.description
		 * @param {Boolean} attachment.embeddedContent
		 * @param {Boolean} attachment.sendAsCalendar
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({ id, name, description, embeddedContent, sendAsCalendar }) => {
			return await patchJSON(this.getPath(`/attachment/${id}`), {
				name: name,
				description: description,
				embeddedContent: embeddedContent,
				sendAsCalendar: sendAsCalendar
			});
		},

		/**
		 * Upload a new attachment.
		 *
		 * @param {FormData} data
		 * @returns {Promise<ApiResponse>}
		 */
		upload: async (data) => {
			// content-type is set automatically by the browser
			return await postMultipart(this.getPath(`/attachment`), data);
		},

		/**
		 * Delete an attachment by its ID.
		 *
		 * @param {string} id
		 * @returns
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/attachment/${id}`));
		}
	};

	/**
	 * campaign is the API for campaign related operations.
	 * @type {Object}
	 * @returns {Promise<ApiResponse>}
	 */
	campaign = {
		/**
		 * Import who reported the campaign email from a CSV file. Column indexes
		 * are zero based and point at the email and report date columns.
		 * @param {string} campaignID
		 * @param {File} file
		 * @param {number} emailColumn
		 * @param {number} dateColumn
		 * @returns {Promise<ApiResponse>}
		 */
		uploadReported: async (campaignID, file, emailColumn, dateColumn) => {
			const formData = new FormData();
			formData.append('file', file);
			const params = new URLSearchParams({
				emailColumn: String(Number(emailColumn)),
				dateColumn: String(Number(dateColumn))
			});
			return await postMultipart(
				this.getPath(`/campaign/${campaignID}/upload/reported?${params.toString()}`),
				formData
			);
		},

		/**
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		anonymize: async (campaignID) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/anonymize`));
		},

		/**
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		anonymizeData: async (campaignID) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/anonymize-data`));
		},

		/**
		 * Set when a closed campaign is anonymized, or clear the date with null.
		 * @param {string} campaignID
		 * @param {string|null} at ISO date
		 * @returns {Promise<ApiResponse>}
		 */
		scheduleAnonymize: async (campaignID, at) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/anonymize/schedule`), { at });
		},

		/**
		 * Set when the data of a closed campaign is anonymized, or clear the date
		 * with null.
		 * @param {string} campaignID
		 * @param {string|null} at ISO date
		 * @returns {Promise<ApiResponse>}
		 */
		scheduleAnonymizeData: async (campaignID, at) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/anonymize-data/schedule`), { at });
		},

		/**
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		close: async (campaignID) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/close`));
		},

		/**
		 * Pause the sending of a campaign. Landing pages and event recording stay
		 * live, only delivery of the remaining recipients stops.
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		pause: async (campaignID) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/pause`));
		},

		/**
		 * Resume a paused campaign, spreading the remaining recipients over a new
		 * delivery window.
		 * @param {string} campaignID
		 * @param {object} window
		 * @param {string} window.sendStartAt  ISO string
		 * @param {string} window.sendEndAt    ISO string
		 * @param {number} [window.jitterMin]  minutes
		 * @param {number} [window.jitterMax]  minutes
		 * @returns {Promise<ApiResponse>}
		 */
		resume: async (campaignID, window) => {
			return postJSON(this.getPath(`/campaign/${campaignID}/resume`), window);
		},

		/**
		 * @param {string} campaignID
		 * @returns
		 */
		exportEvents: async (campaignID) => {
			window.open(this.getPath(`/campaign/${campaignID}/export/events`), '_blank');
		},

		/**
		 * Export campaign submissions as CSV
		 * @param {string} campaignID
		 * @returns
		 */
		exportSubmissions: async (campaignID) => {
			window.open(this.getPath(`/campaign/${campaignID}/export/submissions`), '_blank');
		},

		/**
		 * Generate a PDF report for a campaign
		 * @param {string} campaignID
		 */
		generateReport: async (campaignID) => {
			return await downloadFile(
				this.getPath(`/campaign/${campaignID}/report`),
				'report.pdf',
				'Failed to generate campaign report'
			);
		},

		/**
		 *
		 * @param {object} campaign
		 * @param {string} [campaign.companyID]   uuid
		 * @param {string} campaign.templateID  uuid, the first entry of templateIDs
		 * @param {string[]} [campaign.templateIDs] []uuid, ordered template pool
		 * @param {string} [campaign.templateMixBy] recipient field templates are mixed by
		 * @param {string} [campaign.languageRouteBy] recipient field that picks each
		 * recipient's language (language, country, city, department, position, misc), '' is off
		 * @param {string} [campaign.languageDefault] language code for values with no
		 * route, required with languageRouteBy
		 * @param {Object<string,string>} [campaign.languageRoutes] normalized field value
		 * to language code, at most 500
		 * @param {string} campaign.name
		 * @param {boolean} [campaign.saveSubmittedData]
		 * @param {boolean} [campaign.saveBrowserMetadata]
		 * @param {boolean} [campaign.isAnonymous]
		 * @param {boolean} [campaign.isTest]
		 * @param {boolean} [campaign.obfuscate]
		 * @param {string} campaign.sortField
		 * @param {string} campaign.sortOrder
		 * @param {string} campaign.sendStartAt
		 * @param {string} campaign.sendEndAt
		 * @param {string} [campaign.closeAt]
		 * @param {string} [campaign.anonymizeAt]
		 * @param {string} [campaign.dataAnonymizeAt]
		 * @param {string} [campaign.scheduleAt]
		 * @param {string[]} campaign.recipientGroupIDs []uuid
		 * @param {string[]} campaign.allowDenyIDs []uuid
		 * @param {string} campaign.denyPageID uuid
		 * @param {string} campaign.evasionPageID uuid
		 * @param {Array} [campaign.webhooks] array of webhook configs
		 * @param {Array} [campaign.constraintWeekDays]
		 * @param {string} [campaign.constraintStartTime]
		 * @param {string} [campaign.constraintEndTime]
		 * @param {string} [campaign.constraintTimeZone]
		 * @param {number} [campaign.jitterMin]
		 * @param {number} [campaign.jitterMax]
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			companyID,
			templateID,
			templateIDs,
			templateMixBy,
			languageRouteBy,
			languageDefault,
			languageRoutes,
			name,
			saveSubmittedData,
			saveBrowserMetadata,
			isAnonymous,
			isTest,
			obfuscate,
			sortField,
			sortOrder,
			sendStartAt,
			sendEndAt,
			closeAt,
			anonymizeAt,
			dataAnonymizeAt,
			scheduleAt,
			recipientGroupIDs,
			allowDenyIDs,
			denyPageID,
			evasionPageID,
			webhooks,
			scripts,
			constraintWeekDays,
			constraintStartTime,
			constraintEndTime,
			constraintTimeZone,
			jitterMin,
			jitterMax
		}) => {
			return await postJSON(this.getPath('/campaign'), {
				companyID,
				templateID,
				templateIDs,
				templateMixBy,
				languageRouteBy,
				languageDefault,
				languageRoutes,
				name,
				isAnonymous,
				isTest,
				obfuscate,
				saveSubmittedData,
				saveBrowserMetadata,
				sortField,
				sortOrder,
				sendStartAt,
				sendEndAt,
				closeAt,
				anonymizeAt,
				dataAnonymizeAt,
				scheduleAt,
				recipientGroupIDs,
				allowDenyIDs,
				denyPageID,
				evasionPageID,
				webhooks,
				scripts,
				constraintWeekDays,
				constraintStartTime,
				constraintEndTime,
				constraintTimeZone,
				jitterMin,
				jitterMax
			});
		},

		/**
		 * @param {Object} campaign
		 * @param {string} campaign.id uuid
		 * @param {string} campaign.name
		 * @param {boolean} [campaign.saveSubmittedData]
		 * @param {boolean} [campaign.saveBrowserMetadata]
		 * @param {boolean} [campaign.isAnonymous]
		 * @param {boolean} [campaign.isTest]
		 * @param {boolean} [campaign.obfuscate]
		 * @param {string} campaign.sortField
		 * @param {string} campaign.sortOrder
		 * @param {string} campaign.sendStartAt
		 * @param {string} campaign.sendEndAt
		 * @param {string} [campaign.closeAt]
		 * @param {string} [campaign.anonymizeAt]
		 * @param {string} [campaign.dataAnonymizeAt]
		 * @param {string} [campaign.scheduleAt]
		 * @param {string} campaign.templateID uuid, the first entry of templateIDs
		 * @param {string[]} [campaign.templateIDs] []uuid, ordered template pool
		 * @param {string} [campaign.templateMixBy] recipient field templates are mixed by
		 * @param {string} [campaign.languageRouteBy] recipient field that picks each
		 * recipient's language (language, country, city, department, position, misc), '' is off
		 * @param {string} [campaign.languageDefault] language code for values with no
		 * route, required with languageRouteBy
		 * @param {Object<string,string>} [campaign.languageRoutes] normalized field value
		 * to language code, at most 500
		 * @param {string[]} campaign.recipientGroupIDs []uuid
		 * @param {string[]} campaign.allowDenyIDs []uuid
		 * @param {string} campaign.denyPageID uuid
		 * @param {string} campaign.evasionPageID uuid
		 * @param {Array} [campaign.webhooks] array of webhook configs
		 * @param {Array} [campaign.constraintWeekDays]
		 * @param {string} [campaign.constraintStartTime]
		 * @param {string} [campaign.constraintEndTime]
		 * @param {string} [campaign.constraintTimeZone]
		 * @param {number} [campaign.jitterMin]
		 * @param {number} [campaign.jitterMax]
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			templateID,
			templateIDs,
			templateMixBy,
			languageRouteBy,
			languageDefault,
			languageRoutes,
			name,
			saveSubmittedData,
			saveBrowserMetadata,
			isAnonymous,
			isTest,
			obfuscate,
			sortField,
			sortOrder,
			sendStartAt,
			sendEndAt,
			closeAt,
			anonymizeAt,
			dataAnonymizeAt,
			scheduleAt,
			recipientGroupIDs,
			allowDenyIDs,
			denyPageID,
			evasionPageID,
			webhooks,
			scripts,
			constraintWeekDays,
			constraintStartTime,
			constraintEndTime,
			constraintTimeZone,
			jitterMin,
			jitterMax
		}) => {
			return await postJSON(this.getPath(`/campaign/${id}`), {
				templateID,
				templateIDs,
				templateMixBy,
				languageRouteBy,
				languageDefault,
				languageRoutes,
				name,
				isAnonymous,
				isTest,
				obfuscate,
				saveSubmittedData,
				saveBrowserMetadata,
				sortField,
				sortOrder,
				sendStartAt,
				sendEndAt,
				closeAt,
				anonymizeAt,
				dataAnonymizeAt,
				scheduleAt,
				recipientGroupIDs,
				allowDenyIDs,
				denyPageID,
				evasionPageID,
				webhooks,
				scripts,
				constraintWeekDays,
				constraintStartTime,
				constraintEndTime,
				constraintTimeZone,
				jitterMin,
				jitterMax
			});
		},

		/**
		 * Get a campaign by ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/campaign/${id}`));
		},

		/**
		 * Get the allow listing information of every template in a campaign.
		 *
		 * @param {string} id
		 * @param {string|null} companyID the company in view, null for the global view
		 * @returns {Promise<ApiResponse>}
		 */
		getAllowListing: async (id, companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/campaign/${id}/allow-listing${companyQuery}`));
		},

		/**
		 * Get a campaign by name.
		 *
		 * @param {string} name
		 * @returns {Promise<ApiResponse>}
		 */
		getByName: async (name, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/campaign/name/${name}?${appendQuery(null)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all campaigns using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/campaign?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get all campaigns using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string} start RFC3339NANO
		 * @param {string} end RFC3339NANO
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getWithinDates: async (start, end, options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/campaign/calendar?${appendQuery(options)}${this.appendCompanyQuery(companyID)}&start=${start}&end=${end}`
				)
			);
		},

		/**
		 * Get all active campaigns using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllActive: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/campaign/active?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all upcoming campaigns using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllUpcoming: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/campaign/upcoming?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all active campaigns using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllFinished: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/campaign/finished?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all campaign recipients.
		 *
		 * @param {string} campaignID
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAllCampaignRecipients: async (campaignID, options) => {
			return await getJSON(
				this.getPath(`/campaign/${campaignID}/recipients?${appendQuery(options)}`)
			);
		},

		/**
		 * Get all event types.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getAllEventTypes: async () => {
			return await getJSON(this.getPath(`/campaign/event-types`));
		},

		/**
		 * Get all events by campaign ID.
		 *
		 * @param {string} campaignID
		 * @param {TableURLParams} options
		 * @param {string} since RFC3339NANO
		 * @returns {Promise<ApiResponse>}
		 */
		getAllEventsByCampaignID: async (campaignID, options, since = '') => {
			return await getJSON(
				this.getPath(`/campaign/${campaignID}/events?${appendQuery(options)}&since=${since}`)
			);
		},

		/**
		 * Get all events across campaigns.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @param {string} eventType event name to keep only that type, empty for all
		 * @returns {Promise<ApiResponse>}
		 */
		getAllEvents: async (options, companyID = null, eventType = '') => {
			const typeQuery = eventType ? `&eventType=${encodeURIComponent(eventType)}` : '';
			return await getJSON(
				this.getPath(
					`/campaign/events?${appendQuery(options)}${this.appendCompanyQuery(companyID)}${typeQuery}`
				)
			);
		},

		/**
		 * Get campaigns stats
		 * if no company ID is provided it retrieves the global stats including all companies
		 */
		getStats: async (companyID = null, options = {}) => {
			return await getJSON(
				this.getPath(
					`/campaign/statistics?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get campaign result stats
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		getResultStats: async (campaignID) => {
			return await getJSON(this.getPath(`/campaign/${campaignID}/statistics`));
		},

		/**
		 * Get campaign outcome stats grouped by a recipient attribute, the
		 * template or the language each recipient got. Anonymous and anonymized
		 * campaigns get sizes only with small groups merged.
		 * @param {string} campaignID
		 * @param {'position'|'department'|'template'|'language'} by
		 * @returns {Promise<ApiResponse>}
		 */
		getGroupedResultStats: async (campaignID, by = 'position') => {
			return await getJSON(this.getPath(`/campaign/${campaignID}/grouped-statistics?by=${by}`));
		},

		/**
		 * Whether the campaign has any data to group on. The data is
		 * { hasGroupData, hasTemplateGroupData, hasLanguageGroupData }, the last true when the routes pick more than
		 * one language or the recipients got more than one.
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		getHasGroupData: async (campaignID) => {
			return await getJSON(this.getPath(`/campaign/${campaignID}/has-group-data`));
		},

		/**
		 * Get campaign recipient email.
		 *
		 * @param {string} campaignRecipientID
		 * @returns {Promise<ApiResponse>}
		 */
		getEmail: async (campaignRecipientID) => {
			return await getJSON(this.getPath(`/campaign/recipient/${campaignRecipientID}/email`));
		},

		/**
		 * Set email sent to now
		 *
		 * @param {string} campaignRecipient
		 * @returns {Promise<ApiResponse>}
		 */
		setEmailSent: async (campaignRecipient) => {
			return await postJSON(this.getPath(`/campaign/recipient/${campaignRecipient}/sent`));
		},

		/**
		 * Send message to campaign recipient (works for both email and API senders)
		 *
		 * @param {string} campaignRecipientID
		 * @returns {Promise<ApiResponse>}
		 */
		sendMessage: async (campaignRecipientID) => {
			return await postJSON(this.getPath(`/campaign/recipient/${campaignRecipientID}/send`));
		},

		/**
		 * Send email to campaign recipient (alias for sendMessage for backward compatibility)
		 *
		 * @param {string} campaignRecipientID
		 * @returns {Promise<ApiResponse>}
		 */
		sendEmail: async (campaignRecipientID) => {
			return await postJSON(this.getPath(`/campaign/recipient/${campaignRecipientID}/send`));
		},

		/**
		 * Get campaign recipient landingpage URL.
		 *
		 * @param {string} campaignRecipientID
		 * @return {Promise<ApiResponse>}
		 */
		getURL: async (campaignRecipientID) => {
			return await getJSON(this.getPath(`/campaign/recipient/${campaignRecipientID}/url`));
		},

		/**
		 * Set an operator chosen lure code for a single campaign recipient.
		 *
		 * Responds 409 with the owning campaign when the code is already in use.
		 * Repeat the call with reclaim true to take it over.
		 *
		 * @param {string} campaignRecipientID
		 * @param {string} code
		 * @param {boolean} [reclaim]
		 * @return {Promise<ApiResponse>}
		 */
		setLureCode: async (campaignRecipientID, code, reclaim = false) => {
			return await putJSON(this.getPath(`/campaign/recipient/${campaignRecipientID}/lure-code`), {
				code,
				reclaim
			});
		},

		/**
		 * Delete all device codes for a campaign so every recipient gets a fresh
		 * code (and picks up any proxy change) on their next page visit.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		deleteDeviceCodes: async (id) => {
			return await deleteJSON(this.getPath(`/campaign/${id}/device-codes`));
		},

		/**
		 * Delete a campaign.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/campaign/${id}`));
		},

		/**
		 * Delete a campaign event.
		 *
		 * @param {string} eventID
		 * @returns {Promise<ApiResponse>}
		 */
		deleteEvent: async (eventID) => {
			return await deleteJSON(this.getPath(`/campaign/event/${eventID}`));
		},

		/**
		 * Get campaign statistics by campaign ID.
		 *
		 * @param {string} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		getCampaignStats: async (campaignID) => {
			return await getJSON(this.getPath(`/campaign/${campaignID}/stats`));
		},

		/**
		 * Get all campaign statistics.
		 *
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllCampaignStats: async (companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/campaign/stats/all${companyQuery}`));
		},

		/**
		 * Get all manual campaign statistics (those without campaignID).
		 *
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getManualCampaignStats: async (companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/campaign/stats/manual${companyQuery}`));
		},

		/**
		 * Create manual campaign statistics.
		 *
		 * @param {object} stats
		 * @param {string} stats.campaignName
		 * @param {string} [stats.companyId]
		 * @param {number} stats.totalRecipients
		 * @param {number} stats.emailsSent
		 * @param {number} stats.trackingPixelLoaded
		 * @param {number} stats.websiteVisits
		 * @param {number} stats.dataSubmissions
		 * @param {number} stats.reported
		 * @param {string} [stats.templateName]
		 * @param {string} [stats.campaignType]
		 * @param {string} [stats.campaignStartDate] - ISO date string
		 * @param {string} [stats.campaignEndDate] - ISO date string
		 * @param {string} [stats.campaignClosedAt] - ISO date string
		 * @returns {Promise<ApiResponse>}
		 */
		createStats: async (stats) => {
			return await postJSON(this.getPath('/campaign/stats'), stats);
		},

		/**
		 * Update manual campaign statistics by ID.
		 *
		 * @param {string} statsID
		 * @param {object} stats
		 * @param {string} stats.campaignName
		 * @param {string} [stats.companyId]
		 * @param {number} stats.totalRecipients
		 * @param {number} stats.emailsSent
		 * @param {number} stats.trackingPixelLoaded
		 * @param {number} stats.websiteVisits
		 * @param {number} stats.dataSubmissions
		 * @param {number} stats.reported
		 * @param {string} [stats.templateName]
		 * @param {string} [stats.campaignType]
		 * @param {string} [stats.campaignStartDate] - ISO date string
		 * @param {string} [stats.campaignEndDate] - ISO date string
		 * @param {string} [stats.campaignClosedAt] - ISO date string
		 * @returns {Promise<ApiResponse>}
		 */
		updateStats: async (statsID, stats) => {
			return await putJSON(this.getPath(`/campaign/stats/${statsID}`), stats);
		},

		/**
		 * Delete manual campaign statistics by ID.
		 *
		 * @param {string} statsID
		 * @returns {Promise<ApiResponse>}
		 */
		deleteStats: async (statsID) => {
			return await deleteJSON(this.getPath(`/campaign/stats/${statsID}`));
		}
	};

	/**
	 * program is the API for continuous, self running programs.
	 *
	 * @type {Object}
	 */
	program = {
		/**
		 * Get one page of programs, optionally only those of one list status:
		 * draft, scheduled, active, needs_attention, paused or closed.
		 *
		 * @param {*} options
		 * @param {string|null} companyID
		 * @param {string} [status]
		 * @param {boolean} [allCompanies] without a company, list every company with its name
		 */
		getAll: async (options, companyID, status = '', allCompanies = false) => {
			const statusQuery = status ? `&status=${encodeURIComponent(status)}` : '';
			const allQuery = allCompanies ? '&allCompanies=true' : '';
			return await getJSON(
				this.getPath(
					`/program?${appendQuery(options)}${this.appendCompanyQuery(companyID)}${statusQuery}${allQuery}`
				)
			);
		},
		/**
		 * Count programs per state for the dashboard. Without a company it
		 * counts every company.
		 *
		 * @param {string|null} companyID
		 */
		getStats: async (companyID = null) => {
			return await getJSON(
				this.getPath(
					`/program/statistics?${appendQuery(null)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},
		/**
		 * Programs that run between start and end for the dashboard calendar, paged.
		 *
		 * @param {string} start ISO time
		 * @param {string} end ISO time
		 * @param {*} options
		 * @param {string|null} companyID
		 */
		getWithinDates: async (start, end, options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/program/calendar?${appendQuery(options)}${this.appendCompanyQuery(companyID)}&start=${encodeURIComponent(start)}&end=${encodeURIComponent(end)}`
				)
			);
		},
		getByID: async (id) => {
			return await getJSON(this.getPath(`/program/${id}`));
		},
		/**
		 * Get the allow listing information of every template a program uses.
		 *
		 * @param {string} id
		 * @param {string|null} companyID the company in view, null for the global view
		 * @returns {Promise<ApiResponse>}
		 */
		getAllowListing: async (id, companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/program/${id}/allow-listing${companyQuery}`));
		},
		/**
		 * Create a program. Language routing takes languageRouteBy (language,
		 * country, city, department, position, misc or '' for off),
		 * languageDefault (a language code) and languageRoutes (normalized field
		 * value to language code, at most 500, empty for language). The three are checked as one request, so they are
		 * always sent together.
		 *
		 * @param {Object} program
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (program) => {
			return await postJSON(this.getPath('/program'), program);
		},
		/**
		 * Update a program. Send languageRouteBy, languageDefault and
		 * languageRoutes together, see create.
		 *
		 * @param {string} id
		 * @param {Object} program
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, program) => {
			return await postJSON(this.getPath(`/program/${id}`), program);
		},
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/program/${id}`));
		},
		pause: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/pause`), {});
		},
		resume: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/resume`), {});
		},
		close: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/close`), {});
		},
		/**
		 * Replace the people of a closed program with pseudonyms in every result.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		anonymize: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/anonymize`), {});
		},
		/**
		 * Remove the submitted data, IPs, user agents and browser metadata of a
		 * program while the people stay linked.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		anonymizeData: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/anonymize-data`), {});
		},
		/**
		 * Start a draft or scheduled program now.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		start: async (id) => {
			return await postJSON(this.getPath(`/program/${id}/start`), {});
		},
		/**
		 * Copy a program as a new draft. Another company drops the groups and
		 * any template, filter, page or webhook that company may not use; the
		 * response lists them in data.dropped as {kind, id, name}.
		 *
		 * @param {string} id
		 * @param {string} name
		 * @param {string|null} companyID target company, null for a global program
		 * @returns {Promise<ApiResponse>} data: {id, dropped}
		 */
		clone: async (id, name, companyID) => {
			return await postJSON(this.getPath(`/program/${id}/clone`), {
				name,
				companyID: companyID || null
			});
		},
		/**
		 * Get one page of the recipient events across the sends of a program.
		 * Sorted by the campaign event columns. An anonymous program lists none.
		 *
		 * @param {string} id
		 * @param {TableURLParams} [options]
		 */
		events: async (id, options) => {
			return await getJSON(this.getPath(`/program/${id}/events?${appendQuery(options)}`));
		},
		/**
		 * Get one page of the events of one recipient in a program
		 *
		 * @param {string} id
		 * @param {string} recipientID
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		recipientEvents: async (id, recipientID, options) => {
			return await getJSON(
				this.getPath(
					`/program/${id}/events?${appendQuery(options)}&recipientID=${encodeURIComponent(recipientID)}`
				)
			);
		},
		/**
		 * Get the plan of one recipient in a program
		 *
		 * @param {string} id
		 * @param {string} recipientID
		 * @returns {Promise<ApiResponse>}
		 */
		recipientSchedule: async (id, recipientID) => {
			return await getJSON(
				this.getPath(`/program/${id}/recipients/${encodeURIComponent(recipientID)}/schedule`)
			);
		},
		/**
		 * Get the program results, with the result tiles for a time range
		 * (30d, 90d, 12m or all), or the default of the program when empty.
		 * hasLanguageGroupData is true when results grouped by language have more
		 * than one row, also after Language by is turned off.
		 *
		 * @param {string} id
		 * @param {string} [range]
		 * @returns {Promise<ApiResponse>}
		 */
		results: async (id, range = '') => {
			const query = range ? `?range=${encodeURIComponent(range)}` : '';
			return await getJSON(this.getPath(`/program/${id}/results${query}`));
		},
		/**
		 * Get the results of a program since the start, grouped by the current
		 * department or position of each recipient (named programs), or by the
		 * language each send got. By language an anonymous program, or one whose
		 * Anonymize All began, gets sizes only (outcomesHidden) and small rows
		 * withheld (suppressed).
		 *
		 * @param {string} id
		 * @param {'department'|'position'|'language'} by
		 * @returns {Promise<ApiResponse>}
		 */
		resultGroups: async (id, by) => {
			return await getJSON(
				this.getPath(`/program/${id}/results/groups?by=${encodeURIComponent(by)}`)
			);
		},
		/**
		 * Get the schedule timeline of a program: sends and outcomes per day
		 * before now and planned sends from now on. from and to are YYYY-MM-DD
		 * dates in the program time zone, both empty for the default range.
		 *
		 * @param {string} id
		 * @param {string} [from]
		 * @param {string} [to]
		 * @param {string|null} [companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		timeline: async (id, from = '', to = '', companyID = null) => {
			const params = new URLSearchParams();
			if (from && to) {
				params.set('from', from);
				params.set('to', to);
			}
			if (companyID) params.set('companyID', companyID);
			const query = params.toString();
			return await getJSON(this.getPath(`/program/${id}/timeline${query ? `?${query}` : ''}`));
		},
		/**
		 * Whether automated program reports can be sent for a company, or the
		 * global scope when companyID is empty. Returns { ready, reason }.
		 */
		reportDelivery: async (companyID) => {
			const q = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/program/report-delivery${q}`));
		},
		audience: async (recipientGroupIDs, companyID) => {
			return await postJSON(this.getPath('/program/audience'), {
				recipientGroupIDs,
				companyID: companyID || null
			});
		},
		/**
		 * Get one page of the people of a program. Sort by email, name, status
		 * or next_due_at, search on email and name.
		 *
		 * @param {string} id
		 * @param {TableURLParams} [options]
		 */
		recipients: async (id, options) => {
			return await getJSON(this.getPath(`/program/${id}/recipients?${appendQuery(options)}`));
		},
		/**
		 * Download the program results as CSV
		 *
		 * @param {string} id
		 */
		exportCSV: async (id) => {
			return await downloadFile(
				this.getPath(`/program/${id}/export.csv`),
				'program-results.csv',
				'Failed to export the program results'
			);
		},
		/**
		 * Download the program report PDF for an optional period
		 *
		 * @param {string} id
		 * @param {string} [from] YYYY-MM-DD or RFC 3339
		 * @param {string} [to] YYYY-MM-DD or RFC 3339
		 */
		reportPDF: async (id, from, to) => {
			const q = new URLSearchParams();
			if (from) {
				q.set('from', from);
			}
			if (to) {
				q.set('to', to);
			}
			return await downloadFile(
				this.getPath(`/program/${id}/report.pdf?${q.toString()}`),
				'program-report.pdf',
				'Failed to generate program report'
			);
		},
		/**
		 * Upload a reported CSV for a program
		 *
		 * @param {string} id
		 * @param {File} file
		 * @param {number} emailColumn zero based column index of the email
		 * @param {number|null} [dateColumn] zero based column index of the report time
		 */
		uploadReportedCSV: async (id, file, emailColumn, dateColumn) => {
			const data = new FormData();
			data.append('file', file);
			let q = `emailColumn=${emailColumn}`;
			if (dateColumn !== null && dateColumn !== undefined && dateColumn !== '') {
				q += `&dateColumn=${dateColumn}`;
			}
			return await postMultipart(this.getPath(`/program/${id}/reported?${q}`), data);
		}
	};

	/**
	 * campain templates is the API for campaign template related operations.
	 *
	 * @type {Object}
	 */
	campaignTemplate = {
		/**
		 * Get a campaign template by its ID. The data always holds language (the
		 * template language code) and languages, the more language rows. Each
		 * row always has isUsable and the names of its email and pages
		 * (emailName, beforeLandingPageName, landingPageName,
		 * afterLandingPageName), with or without full.
		 *
		 * @param {string} id
		 * @param {boolean} full retrieve related data
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id, full = false) => {
			let p = this.getPath(`/campaign/template/${id}`);
			if (full) {
				p += '?full';
			}
			return await getJSON(p);
		},

		/**
		 * Get the allow listing information of a campaign template.
		 *
		 * @param {string} id
		 * @param {string|null} companyID the company in view, null for the global view
		 * @returns {Promise<ApiResponse>}
		 */
		getAllowListing: async (id, companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/campaign/template/${id}/allow-listing${companyQuery}`));
		},

		/**
		 * Get all campaign templates using pagination. Each row holds language
		 * and languages, the language rows with isUsable and without the email
		 * and page names.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null, usableOnly = false, tag = '') => {
			return await getJSON(
				this.getPath(
					`/campaign/template?${appendQuery(options)}${this.appendCompanyQuery(companyID)}&usableOnly=${usableOnly}${tag ? `&tag=${encodeURIComponent(tag)}` : ''}`
				)
			);
		},

		/**
		 * Create a new campaign template.
		 *
		 * @param {object} template
		 * @param {string} template.name
		 * @param {string} template.companyID
		 * @param {string} template.domainID
		 * @param {string} template.beforeLandingPageID
		 * @param {string} template.beforeLandingProxyID
		 * @param {string} template.afterLandingPageID
		 * @param {string} template.afterLandingProxyID
		 * @param {string} template.landingPageID
		 * @param {string} template.landingProxyID
		 * @param {string} template.smtpConfigurationID
		 * @param {string} template.apiSenderID
		 * @param {string} template.afterLandingPageRedirectURL
		 * @param {string} template.urlIdentifierID
		 * @param {string} template.stateIdentifierID
		 * @param {string} template.urlPath
		 * @param {string} template.emailID
		 * @param {string} template.lureURLMode
		 * @param {string} template.lureCodeAlgo
		 * @param {number} template.lureCodeLength
		 * @param {string} [template.language] language code of the template's own
		 * email and pages, '' when not set. Required when languages is not empty.
		 * @param {Array<{language: string, emailID: string, beforeLandingPageID: string|null,
		 * landingPageID: string|null, afterLandingPageID: string|null}>|null} [template.languages]
		 * more languages of the template, each with an email and a page for every
		 * stage the template has as a page. A list replaces the stored rows as a
		 * whole, null removes them all, left out keeps them.
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			name,
			companyID,
			domainID,
			beforeLandingPageID,
			beforeLandingProxyID,
			afterLandingPageID,
			afterLandingProxyID,
			landingPageID,
			landingProxyID,
			smtpConfigurationID,
			apiSenderID,
			urlIdentifierID,
			stateIdentifierID,
			afterLandingPageRedirectURL,
			emailID: emailID,
			urlPath: urlPath,
			lureURLMode,
			lureCodeAlgo,
			lureCodeLength,
			isTraining,
			language,
			languages
		}) => {
			return await postJSON(this.getPath('/campaign/template'), {
				name: name,
				companyID: companyID,
				domainID: domainID,
				beforeLandingPageID: beforeLandingPageID,
				beforeLandingProxyID: beforeLandingProxyID,
				afterLandingPageID: afterLandingPageID,
				afterLandingProxyID: afterLandingProxyID,
				landingPageID: landingPageID,
				landingProxyID: landingProxyID,
				smtpConfigurationID: smtpConfigurationID,
				apiSenderID: apiSenderID,
				afterLandingPageRedirectURL: afterLandingPageRedirectURL,
				urlIdentifierID: urlIdentifierID,
				stateIdentifierID: stateIdentifierID,
				emailID: emailID,
				urlPath: urlPath,
				lureURLMode: lureURLMode,
				lureCodeAlgo: lureCodeAlgo,
				lureCodeLength: lureCodeLength,
				isTraining: isTraining,
				language: language,
				languages: languages
			});
		},

		/**
		 * Update a campaign template.
		 *
		 * @param {Object} template
		 * @param {string} template.id
		 * @param {string} template.name
		 * @param {string} template.companyID
		 * @param {string} template.domainID
		 * @param {string} template.beforeLandingPageID
		 * @param {string} template.beforeLandingProxyID
		 * @param {string} template.afterLandingPageID
		 * @param {string} template.afterLandingProxyID
		 * @param {string} template.landingPageID
		 * @param {string} template.landingProxyID
		 * @param {string} template.smtpConfigurationID
		 * @param {string} template.apiSenderID
		 * @param {string} template.afterLandingPageRedirectURL
		 * @param {string} template.emailID
		 * @param {string} template.urlIdentifierID
		 * @param {string} template.stateIdentifierID
		 * @param {string} template.urlPath
		 * @param {string} template.lureURLMode
		 * @param {string} template.lureCodeAlgo
		 * @param {number} template.lureCodeLength
		 * @param {string} [template.language] language code of the template's own
		 * email and pages, '' when not set. Required when languages is not empty.
		 * @param {Array<{language: string, emailID: string, beforeLandingPageID: string|null,
		 * landingPageID: string|null, afterLandingPageID: string|null}>|null} [template.languages]
		 * more languages of the template, each with an email and a page for every
		 * stage the template has as a page. A list replaces the stored rows as a
		 * whole, null removes them all, left out keeps them.
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			name,
			companyID,
			domainID,
			beforeLandingPageID,
			beforeLandingProxyID,
			afterLandingPageID,
			afterLandingProxyID,
			landingPageID,
			landingProxyID,
			smtpConfigurationID,
			apiSenderID,
			afterLandingPageRedirectURL,
			emailID: emailID,
			urlIdentifierID: urlIdentifierID,
			stateIdentifierID: stateIdentifierID,
			urlPath: urlPath,
			lureURLMode,
			lureCodeAlgo,
			lureCodeLength,
			isTraining,
			language,
			languages
		}) => {
			return await postJSON(this.getPath(`/campaign/template/${id}`), {
				name: name,
				companyID: companyID,
				domainID: domainID,
				beforeLandingPageID: beforeLandingPageID,
				beforeLandingProxyID: beforeLandingProxyID,
				afterLandingPageID: afterLandingPageID,
				afterLandingProxyID: afterLandingProxyID,
				landingPageID: landingPageID,
				landingProxyID: landingProxyID,
				smtpConfigurationID: smtpConfigurationID,
				apiSenderID: apiSenderID,
				afterLandingPageRedirectURL: afterLandingPageRedirectURL,
				emailID: emailID,
				urlIdentifierID: urlIdentifierID,
				stateIdentifierID: stateIdentifierID,
				urlPath: urlPath,
				lureURLMode: lureURLMode,
				lureCodeAlgo: lureCodeAlgo,
				lureCodeLength: lureCodeLength,
				isTraining: isTraining,
				language: language,
				languages: languages
			});
		},

		/**
		 * Delete a campaign template.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/campaign/template/${id}`));
		}
	};

	/**
	 * company is the API for company related operations.
	 *
	 * @type {Object}
	 */
	company = {
		/**
		 * Get a company by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/company/${id}`));
		},

		/**
		 * Exports a companies data
		 *
		 * @param {string} id
		 * @returns
		 */
		export: async (id) => {
			window.open(this.getPath(`/company/${id ? id : 'shared'}/export`), '_blank');
		},

		/**
		 * Get all companies using pagination
		 *
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options) => {
			return await getJSON(this.getPath(`/company?${appendQuery(options)}`));
		},

		/**
		 * Create a new company.
		 *
		 * @param {string} name
		 * @param {string} comment
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (name, comment) => {
			return await postJSON(this.getPath(`/company`), {
				name: name,
				comment: comment
			});
		},

		/**
		 * Update a company.
		 *
		 * @param {string} id
		 * @param {string} name
		 * @param {string} comment
		 * @param {string} [color]   #RGB or #RRGGBB, empty string clears it
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, name, comment, color) => {
			const body = {
				name: name,
				comment: comment
			};
			if (color !== undefined) {
				body.color = color;
			}
			return await postJSON(this.getPath(`/company/${id}`), body);
		},

		/**
		 * Delete a company.
		 *
		 * @param {string} id
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/company/${id}`));
		},

		scim: {
			// get the scim config for a company
			getByCompanyID: async (companyID) => {
				return await getJSON(this.getPath(`/company/scim/${companyID}`));
			},
			// upsert the scim config for a company
			upsert: async (companyID, { linkedGroupID, enabled }) => {
				return await postJSON(this.getPath(`/company/scim/${companyID}`), {
					linkedGroupID: linkedGroupID ?? null,
					enabled: enabled
				});
			},
			// rotate the scim bearer token for a company
			rotateToken: async (companyID) => {
				return await postJSON(this.getPath(`/company/scim/${companyID}/token`), {});
			},
			// delete the scim config for a company
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(`/company/scim/${companyID}`));
			},
			// prune the company's disabled (soft-deleted) recipients past the retention window
			prune: async (companyID) => {
				return await postJSON(this.getPath(`/company/scim/${companyID}/prune`), {});
			},
			// clear the disabled mark from the company's deprovisioned recipients
			restore: async (companyID) => {
				return await postJSON(this.getPath(`/company/scim/${companyID}/restore`), {});
			}
		},

		reportConfig: {
			// path for a scope: a company id, or the global default when companyID is null
			scopePath: (companyID) =>
				companyID ? `/company/report-config/${companyID}` : `/report-config`,
			// get the report delivery config for a company, or the global default when companyID is null
			getByCompanyID: async (companyID) => {
				return await getJSON(this.getPath(this.company.reportConfig.scopePath(companyID)));
			},
			// create or update the report delivery config for a company or the global default
			upsert: async (
				companyID,
				{
					enabled,
					sendOnFinish,
					recipientGroupID,
					smtpConfigurationID,
					senderEmail,
					emailSubject,
					emailBody
				}
			) => {
				return await postJSON(this.getPath(this.company.reportConfig.scopePath(companyID)), {
					enabled: enabled,
					sendOnFinish: sendOnFinish,
					recipientGroupID: recipientGroupID ?? null,
					smtpConfigurationID: smtpConfigurationID ?? null,
					senderEmail: senderEmail ?? null,
					emailSubject: emailSubject ?? '',
					emailBody: emailBody ?? ''
				});
			},
			// delete the report delivery config for a company or the global default
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(this.company.reportConfig.scopePath(companyID)));
			},
			// get the report delivery log for a company using pagination
			getLog: async (companyID, options) => {
				return await getJSON(
					this.getPath(`/company/report-config/${companyID}/log?${appendQuery(options)}`)
				);
			},
			// generate the report for a campaign and email it to the configured group now
			sendNow: async (campaignID) => {
				return await postJSON(this.getPath(`/report-config/send/${campaignID}`), {});
			}
		},

		campaignDefaults: {
			// path for a scope: a company id, or the global default when companyID is null
			scopePath: (companyID) =>
				companyID ? `/company/campaign-defaults/${companyID}` : `/campaign-defaults`,
			// get the stored defaults of a company or the global default, data is null when none
			getByCompanyID: async (companyID) => {
				return await getJSON(this.getPath(this.company.campaignDefaults.scopePath(companyID)));
			},
			// get the defaults the new campaign form uses for a company, company values
			// first then global. without a company only the global defaults apply
			getResolved: async (companyID) => {
				const query = companyID ? `?companyID=${encodeURIComponent(companyID)}` : '';
				return await getJSON(this.getPath(`/campaign-defaults/resolved${query}`));
			},
			// store the defaults of a company or the global default, a null field is inherited
			upsert: async (
				companyID,
				{
					closeAfterDays,
					anonymizeAfterDays,
					dataAnonymizeAfterDays,
					isAnonymous,
					saveSubmittedData
				}
			) => {
				return await postJSON(this.getPath(this.company.campaignDefaults.scopePath(companyID)), {
					closeAfterDays: closeAfterDays ?? null,
					anonymizeAfterDays: anonymizeAfterDays ?? null,
					dataAnonymizeAfterDays: dataAnonymizeAfterDays ?? null,
					isAnonymous: isAnonymous ?? null,
					saveSubmittedData: saveSubmittedData ?? null
				});
			},
			// remove the defaults of a company or the global default
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(this.company.campaignDefaults.scopePath(companyID)));
			}
		},

		reportInbox: {
			// path for a scope: a company id, or the global inbox when companyID is null.
			// the global inbox only covers global campaigns.
			scopePath: (companyID) =>
				companyID ? `/company/report-inbox/${companyID}` : `/report-inbox`,
			// body shared by upsert and test. an empty clientSecret keeps the stored one.
			body: ({
				enabled,
				authMode,
				mailbox,
				tenantID,
				clientID,
				clientSecret,
				oauthProviderID
			}) => ({
				enabled: !!enabled,
				authMode: authMode ?? 'app',
				mailbox: mailbox ?? '',
				tenantID: tenantID ?? '',
				clientID: clientID ?? '',
				clientSecret: clientSecret ?? '',
				oauthProviderID: oauthProviderID ?? null
			}),
			// get the report inbox, 404 when none is configured
			getByCompanyID: async (companyID) => {
				return await getJSON(this.getPath(this.company.reportInbox.scopePath(companyID)));
			},
			// create or update the report inbox
			upsert: async (companyID, inbox) => {
				return await postJSON(
					this.getPath(this.company.reportInbox.scopePath(companyID)),
					this.company.reportInbox.body(inbox)
				);
			},
			// delete the report inbox and its stored credentials
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(this.company.reportInbox.scopePath(companyID)));
			},
			// test settings against Microsoft Graph without saving them.
			// returns { ok, steps: [{ name, ok, message }], warnings: [] }
			test: async (companyID, inbox) => {
				return await postJSON(
					this.getPath(`${this.company.reportInbox.scopePath(companyID)}/test`),
					this.company.reportInbox.body(inbox)
				);
			},
			// read the mailbox on the next poller round instead of waiting
			pollNow: async (companyID) => {
				return await postJSON(
					this.getPath(`${this.company.reportInbox.scopePath(companyID)}/poll`),
					{}
				);
			}
		},
		/**
		 * Get the auto-prune orphaned recipients setting for a company.
		 * Returns only the per-company enabled flag.
		 *
		 * @param {string} id - company ID
		 * @returns {Promise<ApiResponse>}
		 */
		getAutoPrune: async (id) => {
			return await getJSON(this.getPath(`/company/${id}/option/auto-prune`));
		},

		/**
		 * Set the auto-prune orphaned recipients setting for a company.
		 *
		 * @param {string} id - company ID
		 * @param {boolean} enabled
		 * @returns {Promise<ApiResponse>}
		 */
		setAutoPrune: async (id, enabled) => {
			return await postJSON(this.getPath(`/company/${id}/option/auto-prune`), {
				enabled: enabled
			});
		}
	};

	/**
	 * domain is the API for domain related operations.
	 */
	domain = {
		/**
		 * creates a new domain.
		 *
		 * @param {object} domain
		 * @param {string} domain.name
		 * @param {string} domain.type
		 * @param {string} domain.proxyTargetDomain
		 * @param {boolean} domain.managedTLS
		 * @param {boolean} domain.ownManagedTLS
		 * @param {boolean} domain.selfSignedTLS
		 * @param {string} domain.ownManagedTLSKey
		 * @param {string} domain.ownManagedTLSPem
		 * @param {boolean} domain.hostWebsite
		 * @param {string} domain.pageContent
		 * @param {string} domain.pageNotFoundContent
		 * @param {string} domain.redirectURL
		 * @param {string} domain.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			name,
			type,
			proxyTargetDomain,
			managedTLS,
			ownManagedTLS,
			selfSignedTLS,
			ownManagedTLSKey,
			ownManagedTLSPem,
			hostWebsite,
			pageContent,
			pageNotFoundContent,
			redirectURL,
			companyID
		}) => {
			return await postJSON(this.getPath('/domain/'), {
				name: name,
				type: type,
				proxyTargetDomain: proxyTargetDomain,
				managedTLS: managedTLS,
				ownManagedTLS: ownManagedTLS,
				selfSignedTLS: selfSignedTLS,
				ownManagedTLSKey: ownManagedTLSKey,
				ownManagedTLSPem: ownManagedTLSPem,
				hostWebsite: hostWebsite,
				pageContent: pageContent,
				pageNotFoundContent: pageNotFoundContent,
				redirectURL: redirectURL,
				companyID: companyID
			});
		},

		/**
		 * updates a domain.
		 *
		 * @param {object} domain
		 * @param {string} domain.id
		 * @param {string} [domain.type]
		 * @param {string} [domain.proxyTargetDomain]
		 * @param {boolean} domain.managedTLS
		 * @param {boolean} domain.ownManagedTLS
		 * @param {boolean} domain.selfSignedTLS
		 * @param {string} domain.ownManagedTLSKey
		 * @param {string} domain.ownManagedTLSPem
		 * @param {boolean} [domain.hostWebsite]
		 * @param {string} [domain.pageContent]
		 * @param {string} [domain.pageNotFoundContent]
		 * @param {string} [domain.redirectURL]
		 * @param {string} domain.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			type,
			proxyTargetDomain,
			managedTLS,
			ownManagedTLS,
			selfSignedTLS,
			ownManagedTLSKey,
			ownManagedTLSPem,
			hostWebsite,
			pageContent,
			pageNotFoundContent,
			redirectURL,
			companyID
		}) => {
			const payload = {
				managedTLS: managedTLS,
				ownManagedTLS: ownManagedTLS,
				selfSignedTLS: selfSignedTLS,
				ownManagedTLSKey: ownManagedTLSKey,
				ownManagedTLSPem: ownManagedTLSPem,
				companyID: companyID
			};

			// conditionally add fields if they are provided
			if (type !== undefined) payload.type = type;
			if (proxyTargetDomain !== undefined) payload.proxyTargetDomain = proxyTargetDomain;
			if (hostWebsite !== undefined) payload.hostWebsite = hostWebsite;
			if (pageContent !== undefined) payload.pageContent = pageContent;
			if (pageNotFoundContent !== undefined) payload.pageNotFoundContent = pageNotFoundContent;
			if (redirectURL !== undefined) payload.redirectURL = redirectURL;

			return await postJSON(this.getPath(`/domain/${id}`), payload);
		},

		/**
		 * deletes a domain.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteReq(this.getPath(`/domain/${id}`));
		},

		/**
		 * gets a domain by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/domain/${id}`));
		},

		/**
		 * get a domain by its name.
		 *
		 * @param {string} name
		 * @returns {Promise<ApiResponse>}
		 */
		getByName: async (name) => {
			return await getJSON(this.getPath(`/domain/name/${name}`));
		},

		/**
		 * get domains
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns  {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/domain?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * get domains subsets
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns  {Promise<ApiResponse>}
		 */
		getAllSubset: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/domain/subset?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * get domains subsets excluding proxy domains
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns  {Promise<ApiResponse>}
		 */
		getAllSubsetWithoutProxies: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/domain/subset/noproxies?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		}
	};

	/**
	 * page s the API for page related operations.
	 */
	page = {
		/**
		 * Get a page by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/page/${id}`));
		},

		/**
		 * Get all pages using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/page?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get page content by id
		 */
		getContentByID: async (id) => {
			return await getJSON(this.getPath(`/page/${id}/content`));
		},

		/**
		 * Get all pages using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getOverviews: async (options, companyID = null, tag = '') => {
			return await getJSON(
				this.getPath(
					`/page/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}${tag ? `&tag=${encodeURIComponent(tag)}` : ''}`
				)
			);
		},

		/**
		 * Create a new page.
		 *
		 * @param {string} name
		 * @param {string} content
		 * @param {string} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (name, content, companyID) => {
			const payload = {
				name: name,
				content: content,
				companyID: companyID
			};
			return await postJSON(this.getPath('/page'), payload);
		},

		/**
		 * Update a page.
		 *
		 * @param {string} id
		 * @param {object} page
		 * @param {string} page.name
		 * @param {string} page.content
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, page) => {
			return await patchJSON(this.getPath(`/page/${id}`), page);
		},

		/**
		 * Delete a page.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/page/${id}`));
		}
	};

	/**
	 * log is the API for log related operations.
	 */
	log = {
		/**
		 * Get the log level.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getLevel: async () => {
			return await getJSON(this.getPath('/log'));
		},

		/**
		 * Set the log level.
		 *
		 * @param {string} level
		 * @param {string} dbLevel
		 * @returns {Promise<ApiResponse>}
		 */
		setLevel: async (level, dbLevel) => {
			return await postJSON(this.getPath('/log'), {
				level: level,
				dbLevel: dbLevel
			});
		},

		/**
		 * Test the log levels. Can only be observed in the backend logs.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		testLevels: async () => {
			return await getJSON(this.getPath('/log/test'));
		}
	};

	/**
	 * email is the API for email related operations.
	 */
	email = {
		/**
		 * Add attachments to a email.
		 *
		 * @param {string} emailID
		 * @param {Array<{id: string, isInline: boolean}>} attachments - Array of attachment objects with id and isInline flag
		 * @returns {Promise<ApiResponse>}
		 */
		addAttachments: async (emailID, attachments) => {
			return await postJSON(this.getPath(`/email/${emailID}/attachment`), {
				attachments: attachments
			});
		},

		/**
		 * Remove an attachment from a email.
		 *
		 * @param {string} emailID
		 * @param {string} attachmentID
		 * @returns
		 */
		removeAttachment: async (emailID, attachmentID) => {
			return await deleteJSON(this.getPath(`/email/${emailID}/attachment`), {
				attachmentID: attachmentID
			});
		},

		/**
		 * Get a email by ID.
		 *
		 * @param {string} id
		 * @param {string|null} [companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id, companyID = null) => {
			const companyQuery = companyID ? `?${this.companyQuery(companyID)}` : '';
			return await getJSON(this.getPath(`/email/${id}${companyQuery}`));
		},

		/**
		 * Get the content of a email by ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getContentByID: async (id) => {
			return await getJSON(this.getPath(`/email/${id}/content`));
		},

		/**
		 * Get all emails using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/email?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get all email overviews
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getOverviews: async (options, companyID = null, tag = '') => {
			return await getJSON(
				this.getPath(
					`/email/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}${tag ? `&tag=${encodeURIComponent(tag)}` : ''}`
				)
			);
		},

		/**
		 * Send a test email
		 *
		 *
		 * @param {object} params
		 * @param {string} params.id
		 * @param {string} params.smtpID
		 * @param {string} params.domainID
		 * @param {string} params.recipientID
		 * @returns {Promise<ApiResponse>}
		 */
		sendTest: async ({ id: emailID, smtpID, domainID, recipientID }) => {
			return await postJSON(this.getPath(`/email/${emailID}/send-test`), {
				smtpID: smtpID,
				recipientID: recipientID,
				domainID: domainID
			});
		},

		/**
		 * Create a new email.
		 *
		 * @param {Object} email
		 * @param {string} email.name
		 * @param {string} email.content
		 * @param {string} email.mailEnvelopeFrom
		 * @param {string} email.mailHeaderFrom
		 * @param {string} email.mailHeaderSubject
		 * @param {bool} email.addTrackingPixel
		 * @param {string} [email.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (email) => {
			return await postJSON(this.getPath('/email'), email);
		},

		/**
		 * Update a email.
		 *
		 * @param {Object} email
		 * @param {string} email.id
		 * @param {string} [email.name]
		 * @param {string} [email.content]
		 * @param {string} [email.mailEnvelopeFrom]
		 * @param {string} [email.mailHeaderFrom]
		 * @param {string} [email.mailHeaderSubject]
		 * @param {boolean} [email.addTrackingPixel]
		 * @param {string} [email.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			name,
			content,
			mailEnvelopeFrom,
			mailHeaderFrom,
			mailHeaderSubject,
			addTrackingPixel,
			companyID
		}) => {
			return await postJSON(this.getPath(`/email/${id}`), {
				name: name,
				content: content,
				mailEnvelopeFrom: mailEnvelopeFrom,
				mailHeaderSubject: mailHeaderSubject,
				mailHeaderFrom: mailHeaderFrom,
				addTrackingPixel: addTrackingPixel,
				companyID: companyID
			});
		},

		/**
		 * Delete a email.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/email/${id}`));
		}
	};

	/**
	 * session is the API for session related operations.
	 */
	session = {
		/**
		 * Ping session.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		ping: async () => {
			return await getJSON(this.getPath(`/session/ping`));
		},

		/**
		 * Tells whether there is a signed in session, without a 401 when there is none.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		state: async () => {
			return await getJSON(this.getPath(`/session/state`));
		},

		/**
		 * Revoke a session.
		 *
		 * @param {string} sessionID
		 * @returns {Promise<ApiResponse>}
		 */
		revoke: async (sessionID) => {
			return await deleteReq(this.getPath(`/session/${sessionID}`));
		}
	};

	/**
	 * smtpConfiguration is the API for SMTPConfiguration related operations.
	 */
	smtpConfiguration = {
		/**
		 * Get all SMTPConfigurations using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID) => {
			return await getJSON(
				this.getPath(
					`/smtp-configuration?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get a SMTPConfiguration by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/smtp-configuration/${id}`));
		},

		/**
		 * Send a test email using the configuration.
		 *
		 * @param {string} id
		 * @param {Object} data
		 * @param {string} data.email
		 * @param {string} data.mailFrom
		 * @returns {Promise<ApiResponse>}
		 */
		sendTestEmail: async (id, data) => {
			return await postJSON(this.getPath(`/smtp-configuration/${id}/test-email`), data);
		},

		/**
		 * Create a new SMTPConfiguration.
		 *
		 * @param {Object} configuration
		 * @param {string} configuration.name
		 * @param {string} configuration.host
		 * @param {number} configuration.port
		 * @param {string} configuration.username
		 * @param {string} configuration.password
		 * @param {boolean} configuration.ignoreCertErrors
		 * @param {string} configuration.helo
		 * @param {string} configuration.companyID
		 * @returns
		 */
		create: async (configuration) => {
			return await postJSON(this.getPath('/smtp-configuration'), configuration);
		},

		/**
		 * Update a SMTPConfiguration.
		 *
		 * @param {Object} configuration
		 * @param {string} configuration.id
		 * @param {string} configuration.name
		 * @param {string} configuration.host
		 * @param {number} configuration.port
		 * @param {string} configuration.username
		 * @param {string} configuration.password
		 * @param {boolean} configuration.ignoreCertErrors
		 * @param {string} configuration.helo
		 * @param {string} configuration.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (configuration) => {
			return await patchJSON(
				this.getPath(`/smtp-configuration/${configuration.id}`),
				configuration
			);
		},

		/**
		 * Delete a SMTPConfiguration.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/smtp-configuration/${id}`));
		},

		/**
		 * Add a new SMTP header to a SMTPConfiguration.
		 *
		 * @param {string} smtpConfigurationID
		 * @param {string} key
		 * @param {string} value
		 * @returns {Promise<ApiResponse>}
		 */
		addHeader: async (smtpConfigurationID, key, value) => {
			return await patchJSON(this.getPath(`/smtp-configuration/${smtpConfigurationID}/header`), {
				key: key,
				value: value
			});
		},

		/**
		 * Delete a SMTP header from a SMTPConfiguration.
		 *
		 * @param {string} smtpConfigurationID
		 * @param {string} headerID
		 * @returns {Promise<ApiResponse>}
		 */
		deleteHeader: async (smtpConfigurationID, headerID) => {
			return await deleteJSON(
				this.getPath(`/smtp-configuration/${smtpConfigurationID}/header/${headerID}`)
			);
		}
	};

	/**
	 * oauthProvider is the API for OAuth Provider related operations.
	 */
	oauthProvider = {
		/**
		 * Get all OAuth Providers using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID) => {
			return await getJSON(
				this.getPath(`/oauth-provider?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get an OAuth Provider by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/oauth-provider/${id}`));
		},

		/**
		 * Create a new OAuth Provider.
		 *
		 * @param {Object} provider
		 * @param {string} provider.name
		 * @param {string} provider.clientID
		 * @param {string} provider.clientSecret
		 * @param {string} provider.authURL
		 * @param {string} provider.tokenURL
		 * @param {string} provider.scopes
		 * @param {string} provider.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (provider) => {
			return await postJSON(this.getPath('/oauth-provider'), provider);
		},

		/**
		 * Update an OAuth Provider.
		 *
		 * @param {Object} provider
		 * @param {string} provider.id
		 * @param {string} provider.name
		 * @param {string} provider.clientID
		 * @param {string} provider.clientSecret
		 * @param {string} provider.authURL
		 * @param {string} provider.tokenURL
		 * @param {string} provider.scopes
		 * @param {string} provider.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (provider) => {
			return await patchJSON(this.getPath(`/oauth-provider/${provider.id}`), provider);
		},

		/**
		 * Delete an OAuth Provider.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/oauth-provider/${id}`));
		},

		/**
		 * Get the authorization URL for an OAuth Provider.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getAuthorizationURL: async (id) => {
			return await getJSON(this.getPath(`/oauth-authorize/${id}`));
		},

		/**
		 * Get the result of an authorization flow started with the state token.
		 *
		 * @param {string} id
		 * @param {string} state
		 * @returns {Promise<ApiResponse>}
		 */
		getAuthorizationStatus: async (id, state) => {
			return await getJSON(
				this.getPath(`/oauth-authorize/${id}/status?state=${encodeURIComponent(state)}`)
			);
		},

		/**
		 * Remove authorization tokens from an OAuth Provider.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		removeAuthorization: async (id) => {
			return await postJSON(this.getPath(`/oauth-provider/${id}/remove-authorization`), {});
		},

		/**
		 * Import authorized OAuth tokens.
		 *
		 * @param {Array<{access_token: string, refresh_token: string, client_id: string, expires_at: number, name: string, user: string, scope: string, token_url?: string, created_at?: number}>} tokens
		 * @returns {Promise<ApiResponse>}
		 */
		importTokens: async (tokens) => {
			return await postJSON(this.getPath('/oauth-provider/import-tokens'), tokens);
		},

		/**
		 * Export OAuth tokens for a provider.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		exportTokens: async (id) => {
			return await getJSON(this.getPath(`/oauth-provider/${id}/export-tokens`));
		}
	};

	/**
	 * user is the API for user related operations - these actions also affect the user's sessions
	 */
	user = {
		/**
		 * Create a new user
		 *
		 * @param {Object} user
		 * @param {string} user.username
		 * @param {string} user.password
		 * @param {string} user.email
		 * @param {string} user.fullname
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({ username, password, email, fullname }) => {
			return await postJSON(this.getPath(`/user`), {
				username,
				password,
				email,
				fullname
			});
		},

		/**
		 * Delete a user by ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/user/${id}`));
		},

		/**
		 * Get all users using pagination.
		 *
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options) => {
			return await getJSON(this.getPath(`/user?${appendQuery(options)}`));
		},

		/**
		 * Get a user by ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 * */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/user/${id}`));
		},

		/**
		 * Get user's sessions.
		 *
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAllSessions: async (options) => {
			return await getJSON(this.getPath(`/user/sessions?${appendQuery(options)}`));
		},

		/**
		 * Update a user.
		 *
		 * @param {Object} user
		 * @param {string} user.id
		 * @param {string} user.username
		 * @param {string} user.email
		 * @param {string} user.fullname
		 * @returns {Promise<ApiResponse>}
		 */
		updateByID: async ({ id, username, email, fullname }) => {
			return await postJSON(this.getPath(`/user/${id}`), {
				username: username,
				email: email,
				name: fullname
			});
		},

		/**
		 * Get user's api key in a masked format.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getAPIKeyMasked: async () => {
			return await getJSON(this.getPath(`/user/api`));
		},

		/**
		 * Upsert the logged-in users api key
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		upsertAPIKey: async () => {
			return await postJSON(this.getPath(`/user/api`), {});
		},

		/**
		 * Removes the logged-in users api key
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		removeAPIKey: async () => {
			return await deleteJSON(this.getPath(`/user/api`), {});
		},

		/**
		 * Login.
		 *
		 * @param {string} username
		 * @param {string} password
		 * @returns {Promise<ApiResponse>}
		 */
		login: async (username, password) => {
			return await postJSON(this.getPath(`/user/login`), {
				username,
				password
			});
		},

		/**
		 * Login with TOTP MFA.
		 *
		 * @param {string} username
		 * @param {string} password
		 * @param {string} token
		 * @returns {Promise<ApiResponse>}
		 * */
		loginTOTP: async (username, password, token) => {
			return await postJSON(this.getPath(`/user/login`), {
				username,
				password,
				totp: token
			});
		},

		/**
		 * Login with MFA recovery code.
		 *
		 * @param {string} username
		 * @param {string} password
		 * @param {string} recoveryCode
		 * @returns {Promise<ApiResponse>}
		 * */
		loginMFARecoveryCode: async (username, password, recoveryCode) => {
			return await postJSON(this.getPath(`/user/login`), {
				username,
				password,
				totp: '',
				recoveryCode: recoveryCode
			});
		},

		/**
		 * Login with a passkey.
		 *
		 * @param {string} username
		 * @param {string} password
		 * @param {string} ceremony
		 * @param {object} credential the answer of getPasskey
		 * @returns {Promise<ApiResponse>}
		 * */
		loginPasskey: async (username, password, ceremony, credential) => {
			return await postJSON(this.getPath(`/user/login`), {
				username,
				password,
				passkey: { ceremony, credential }
			});
		},

		/**
		 * The passkeys of the logged in user.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getPasskeys: async () => {
			return await getJSON(this.getPath(`/user/mfa/passkey`));
		},

		/**
		 * Starts adding a passkey.
		 *
		 * @param {string} password
		 * @returns {Promise<ApiResponse>}
		 */
		registerPasskey: async (password) => {
			return await postJSON(this.getPath(`/user/mfa/passkey/register`), { password });
		},

		/**
		 * Saves a new passkey.
		 *
		 * @param {string} ceremony
		 * @param {string} name
		 * @param {object} credential the answer of createPasskey
		 * @returns {Promise<ApiResponse>}
		 */
		registerPasskeyVerify: async (ceremony, name, credential) => {
			return await postJSON(this.getPath(`/user/mfa/passkey/register/verify`), {
				ceremony,
				name,
				credential
			});
		},

		/**
		 * Removes a passkey.
		 *
		 * @param {string} id
		 * @param {string} password
		 * @returns {Promise<ApiResponse>}
		 */
		removePasskey: async (id, password) => {
			return await postJSON(this.getPath(`/user/mfa/passkey/${encodeURIComponent(id)}/remove`), {
				password
			});
		},

		/**
		 * Log out.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		logout: async () => {
			return await postJSON(this.getPath(`/user/logout`));
		},

		/**
		 * Change the user's username
		 *
		 * @param {string} newUsername
		 * @returns {Promise<ApiResponse>}
		 */
		changeUsername: async (newUsername) => {
			return await postJSON(this.getPath(`/user/username`), {
				username: newUsername
			});
		},

		/**
		 * Change the user's full name
		 *
		 * @param {string} newFullname
		 * @returns {Promise<ApiResponse>}
		 */
		changeFullname: async (newFullname) => {
			return await postJSON(this.getPath(`/user/fullname`), {
				fullname: newFullname
			});
		},

		/**
		 * Change the user's password
		 *
		 * @param {string} currentPassword
		 * @param {string} newPassword
		 * @returns {Promise<ApiResponse>}
		 */
		changePassword: async (currentPassword, newPassword) => {
			return await postJSON(this.getPath(`/user/password`), {
				currentPassword,
				newPassword
			});
		},

		/**
		 *
		 * @param {string} password
		 * @returns {Promise<ApiResponse>}
		 */
		setupTOTPMFA: async (password) => {
			return await postJSON(this.getPath(`/user/mfa/totp/setup`), {
				password: password
			});
		},

		/**
		 * Verify TOTP MFA setup
		 *
		 * @param {string} token
		 * @returns {Promise<ApiResponse>}
		 */
		setupVerifyTOTPMFA: async (token) => {
			return await postJSON(this.getPath(`/user/mfa/totp/setup/verify`), {
				token: token
			});
		},

		/**
		 * Check if TOTP MFA is enabled
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		isTOTPMFAEnabled: async () => {
			return await getJSON(this.getPath(`/user/mfa/totp`));
		},

		/**
		 * Verify TOTP MFA
		 *
		 * @param {string} token
		 * @returns
		 */
		verifyTOTPMFA: async (token) => {
			return await postJSON(this.getPath(`/user/mfa/totp/verify`), {
				token: token
			});
		},

		/**
		 * Disable TOTP MFA
		 * Requires the TOTP token to complete
		 *
		 * @param {string} totpToken
		 * @returns
		 */
		disableTOTPMFA: async (totpToken = '') => {
			return await postJSON(this.getPath(`/user/mfa/totp`), {
				token: totpToken
			});
		},

		/**
		 * Disable TOTP MFA
		 * Requires the TOTP token to complete
		 *
		 * @param {string} userID
		 * @returns
		 */
		invalidateSessions: async (userID = '') => {
			if (userID) {
				return await postJSON(this.getPath(`/user/sessions/invalidate`), { userID });
			}
			const res = await fetch(this.getPath(`/user/sessions/invalidate`), {
				method: 'POST',
				headers: {
					'Content-Type': 'application/json'
				}
			});
			let body = {};
			try {
				body = await res.json();
			} catch (e) {
				body = {
					success: false,
					error: 'invalid JSON in response'
				};
			}
			return newResponse(body.success, res.status, body.error, body.data);
		}
	};

	/**
	 * option is the API settings.
	 */
	option = {
		/**
		 * Get setting by key.
		 *
		 * @param {'is_installed'|'max_file_upload_size_mb'|'repeat_offender_months'|'sso_login'|'display_mode'|'obfuscation_template'|'report_pdf_enabled'|'time_zone'|'report_screenshot_wait_seconds'} key
		 * @returns {Promise<ApiResponse>}
		 */
		get: async (key) => {
			return await getJSON(this.getPath(`/option/${key}`));
		},

		/**
		 * Get the global auto-prune orphaned recipients setting.
		 * Returns the full option including per-company entries.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getAutoPrune: async () => {
			return await getJSON(this.getPath(`/option/auto-prune`));
		},

		/**
		 * Set the global auto-prune orphaned recipients setting.
		 * The full option object (including per-company entries) must be supplied.
		 *
		 * @param {{ enabled: boolean, companies?: string[] }} option
		 * @returns {Promise<ApiResponse>}
		 */
		setAutoPrune: async (option) => {
			return await postJSON(this.getPath(`/option/auto-prune`), option);
		},

		/**
		 * Get the global SCIM domain. Empty string means SCIM serving is disabled.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getScimDomain: async () => {
			return await getJSON(this.getPath(`/option/scim-domain`));
		},

		/**
		 * Set the global SCIM domain. Pass an empty string to disable SCIM serving.
		 * The value must be an existing global domain.
		 *
		 * @param {string} domain
		 * @returns {Promise<ApiResponse>}
		 */
		setScimDomain: async (domain) => {
			return await postJSON(this.getPath(`/option/scim-domain`), { domain });
		},

		/**
		 * Get the SCIM soft-delete retention window in days.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getScimRetentionDays: async () => {
			return await getJSON(this.getPath(`/option/scim-retention-days`));
		},

		/**
		 * Set the SCIM soft-delete retention window in days. Disabled recipients are
		 * pruned (anonymized + deleted) after this many days.
		 *
		 * @param {number} days
		 * @returns {Promise<ApiResponse>}
		 */
		setScimRetentionDays: async (days) => {
			return await postJSON(this.getPath(`/option/scim-retention-days`), { days });
		},

		/**
		 * Set setting by key and value.
		 *
		 * @param {'max_file_upload_size_mb'|'repeat_offender_months'|'sso_login'|'display_mode'|'obfuscation_template'|'report_pdf_enabled'|'time_zone'|'report_screenshot_wait_seconds'} key
		 * @param {string} value
		 * @returns {Promise<ApiResponse>}
		 */
		set: async (key, value) => {
			return await postJSON(this.getPath(`/option`), {
				key: key,
				value: value
			});
		}
	};

	/**
	 * log is the API for log related operations.
	 */
	recipient = {
		/**
		 * Get all recipients using pagination.
		 *
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		countRepeatOffenders: async (companyID = null) => {
			return await getJSON(
				this.getPath(
					`/recipient/repeat-offenders?${appendQuery(null)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all recipients using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/recipient?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get all orphaned recipients (recipients not in any group) using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getOrphaned: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/recipient/orphaned?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Delete all orphaned recipients (recipients not in any group).
		 *
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		deleteAllOrphaned: async (companyID = null) => {
			return await deleteReq(
				this.getPath(`/recipient/orphaned/delete?${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get campaign events related by recipient id and optional campaign id
		 *
		 * @param {string} recipientID
		 * @param {TableURLParams} options
		 * @param {string} [campaignID]
		 * @returns {Promise<ApiResponse>}
		 */
		getEvents: async (recipientID, options, campaignID) => {
			let path = `/recipient/${recipientID}/events?${appendQuery(options)}`;
			if (campaignID) {
				path += `&campaignID=${campaignID}`;
			}
			return await getJSON(this.getPath(path));
		},

		/**
		 * Get a recipient stats by ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getStatsByID: async (id) => {
			return await getJSON(this.getPath(`/recipient/${id}/stats`));
		},

		/**
		 * Get one page of the programs a recipient is enrolled in with their
		 * activity there. Anonymous programs only give the name and enrollment status.
		 *
		 * @param {string} id
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getPrograms: async (id, options) => {
			return await getJSON(this.getPath(`/recipient/${id}/programs?${appendQuery(options)}`));
		},

		/**
		 * Get a recipient by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/recipient/${id}`));
		},

		/**
		 * Update a recipient.
		 *
		 * @param {object} recipient
		 * @param {string} recipient.id
		 * @param {string} recipient.email
		 * @param {string} recipient.phone
		 * @param {string} recipient.extraIdentifier
		 * @param {string} recipient.firstName
		 * @param {string} recipient.lastName
		 * @param {string} recipient.position
		 * @param {string} recipient.department
		 * @param {string} recipient.city
		 * @param {string} recipient.country
		 * @param {string} recipient.misc
		 * @param {string} [recipient.language] a code of the language list, '' for none
		 * @param {string} recipient.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			email,
			phone,
			extraIdentifier,
			firstName,
			lastName,
			position,
			department,
			city,
			country,
			misc,
			language,
			companyID
		}) => {
			return await patchJSON(this.getPath(`/recipient/${id}`), {
				email: email,
				phone: phone,
				extraIdentifier: extraIdentifier,
				firstName: firstName,
				lastName: lastName,
				position: position,
				department: department,
				city: city,
				country: country,
				misc: misc,
				language: language,
				companyID: companyID
			});
		},

		/**
		 * Create a new recipient.
		 *
		 * @param {object} recipient
		 * @param {string} recipient.email
		 * @param {string} recipient.phone
		 * @param {string} recipient.extraIdentifier
		 * @param {string} recipient.firstName
		 * @param {string} recipient.lastName
		 * @param {string} recipient.position
		 * @param {string} recipient.department
		 * @param {string} recipient.city
		 * @param {string} recipient.country
		 * @param {string} recipient.misc
		 * @param {string} [recipient.language] a code of the language list, '' for none
		 * @param {string} recipient.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			email,
			phone,
			extraIdentifier,
			firstName,
			lastName,
			position,
			department,
			city,
			country,
			misc,
			language,
			companyID
		}) => {
			return await postJSON(this.getPath('/recipient/'), {
				email: email,
				phone: phone,
				extraIdentifier: extraIdentifier,
				firstName: firstName,
				lastName: lastName,
				position: position,
				department: department,
				city: city,
				country: country,
				misc: misc,
				language: language,
				companyID: companyID
			});
		},

		/**
		 * Delete a recipient.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/recipient/${id}`));
		},

		/**
		 * Create a new recipient group.
		 *
		 * @param {string} name
		 * @param {string} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		createGroup: async (name, companyID) => {
			return await postJSON(this.getPath('/recipient/group'), {
				name: name,
				companyID: companyID
			});
		},

		/**
		 * Create a dynamic recipient group.
		 *
		 * @param {string} name
		 * @param {string|null} companyID
		 * @param {string} filterField - recipient attribute to filter on (position, department, city, country, misc, language)
		 * @param {string} filterValue - value to match against the filter field
		 * @returns {Promise<ApiResponse>}
		 */
		createDynamicGroup: async (name, companyID, filterField, filterValue) => {
			return await postJSON(this.getPath('/recipient/group'), {
				name: name,
				companyID: companyID,
				isDynamic: true,
				filterField: filterField,
				filterValue: filterValue
			});
		},

		/**
		 * Update a recipient group - not the recipients in the group.
		 *
		 * @param {object} group
		 * @param {string} group.id
		 * @param {string} [group.name ]
		 * @param {string} [group.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		updateGroup: async ({ id, name, companyID }) => {
			return await patchJSON(this.getPath(`/recipient/group/${id}`), {
				name: name,
				companyID: companyID
			});
		},

		/**
		 * Update a dynamic recipient group.
		 *
		 * @param {object} group
		 * @param {string} group.id
		 * @param {string} [group.name]
		 * @param {string} [group.filterField]
		 * @param {string} [group.filterValue]
		 * @returns {Promise<ApiResponse>}
		 */
		updateDynamicGroup: async ({ id, name, filterField, filterValue }) => {
			return await patchJSON(this.getPath(`/recipient/group/${id}`), {
				name: name,
				isDynamic: true,
				filterField: filterField,
				filterValue: filterValue
			});
		},

		/**
		 * Get all recipient groups using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllGroups: async (options, companyID) => {
			return await getJSON(
				this.getPath(
					`/recipient/group?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get all recipients in a group using pagination.
		 *
		 * @param {string} id
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAllByGroupID: async (id, options) => {
			return await getJSON(
				this.getPath(`/recipient/group/${id}/recipients?${appendQuery(options)}`)
			);
		},

		/**
		 * Get the values of a recipient field over the members of groups, for
		 * mapping them to languages. Values are normalized and merged the way
		 * language routes match them, the most common first, at most 500.
		 * The data is { field, values: [{ key, values, count }], total,
		 * truncated, emptyCount, unlistedCount }. truncated is true when some
		 * values are not listed, total is then more than values.length (it can
		 * be a little high when there are very many values). emptyCount is how
		 * many members have no value, unlistedCount how many have a value that
		 * is not listed, so the listed counts plus emptyCount plus
		 * unlistedCount are all members.
		 *
		 * @param {string} field language, country, city, department, position or misc
		 * @param {string[]} groupIDs
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getGroupFieldValues: async (field, groupIDs, companyID) => {
			const query = new URLSearchParams({
				field: field,
				groupIDs: (groupIDs || []).join(',')
			});
			return await getJSON(
				this.getPath(
					`/recipient/group/field-values?${query.toString()}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get a recipient group by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getGroupByID: async (id) => {
			return await getJSON(this.getPath(`/recipient/group/${id}`));
		},

		/**
		 * Import recipients.
		 *
		 * @param {Object} import
		 * @param {ImportRecipient[]} import.recipients
		 * @param {string} import.companyID
		 * @param {boolean} import.ignoreOverwriteEmptyFields existing recipient data for empty fields
		 * @param {Array<{file: string, line: number}>} [import.notUTF8] lines of the files that are not UTF-8
		 * @returns {Promise<ApiResponse>}
		 */
		import: async ({ recipients, companyID, ignoreOverwriteEmptyFields = false, notUTF8 = [] }) => {
			return await postJSON(this.getPath(`/recipient/import`), {
				recipients: recipients,
				ignoreOverwriteEmptyFields: ignoreOverwriteEmptyFields,
				companyID: companyID,
				notUTF8: notUTF8
			});
		},

		/**
		 * Import recipients to a group.
		 *
		 * @param {Object} import
		 * @param {ImportRecipient[]} import.recipients
		 * @param {string} import.groupID
		 * @param {string} import.companyID
		 * @param {boolean} import.ignoreOverwriteEmptyFields existing recipient data for empty fields
		 * @param {Array<{file: string, line: number}>} [import.notUTF8] lines of the files that are not UTF-8
		 * @returns {Promise<ApiResponse>}
		 */
		importToGroup: async ({
			recipients,
			groupID,
			companyID,
			ignoreOverwriteEmptyFields = false,
			notUTF8 = []
		}) => {
			return await putJSON(this.getPath(`/recipient/group/${groupID}/import`), {
				recipients: recipients,
				ignoreOverwriteEmptyFields: ignoreOverwriteEmptyFields,
				companyID: companyID,
				notUTF8: notUTF8
			});
		},

		/**
		 * @param {string} recipientID
		 * @returns
		 */
		export: async (recipientID) => {
			window.open(this.getPath(`/recipient/${recipientID}/export`), '_blank');
		},

		/**
		 * Add recipients to a group.
		 *
		 * @param {string} groupID
		 * @param {string[]} recipients IDs of the recipients
		 * @returns {Promise<ApiResponse>}
		 */
		addToGroup: async (groupID, recipients) => {
			return await postJSON(this.getPath(`/recipient/group/${groupID}/recipients`), {
				recipientIDs: recipients
			});
		},

		/**
		 * Remove recipients from a group.
		 *
		 * @param {string} groupID
		 * @param {string[]} recipients IDs of the recipients
		 * @returns {Promise<ApiResponse>}
		 */
		removeFromGroup: async (groupID, recipients) => {
			return await deleteJSON(this.getPath(`/recipient/group/${groupID}/recipients`), {
				recipientIDs: recipients
			});
		},

		/**
		 * Delete a recipient group.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		deleteGroup: async (id) => {
			return await deleteJSON(this.getPath(`/recipient/group/${id}`));
		}
	};

	/**
	 * api sender is the API for the API sender related operations.
	 *
	 * @type {Object}
	 **/
	apiSender = {
		/**
		 * Create a new API sender.
		 *
		 * @param {Object} sender
		 * @param {string} sender.name
		 * @param {string} sender.apiKey
		 * @param {string} sender.companyID
		 * @param {string} sender.customField1
		 * @param {string} sender.customField2
		 * @param {string} sender.customField3
		 * @param {string} sender.customField4
		 * @param {string} sender.oauthProviderID
		 * @param {string} sender.requestMethod
		 * @param {string} sender.requestURL
		 * @param {APISenderHeader[]} sender.requestHeaders
		 * @param {string} sender.requestBody
		 * @param {string|number} sender.expectedResponseStatusCode
		 * @param {APISenderHeader[]} sender.expectedResponseHeaders
		 * @param {string} sender.expectedResponseBody
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			name,
			apiKey,
			companyID,
			customField1,
			customField2,
			customField3,
			customField4,
			oauthProviderID,
			requestMethod,
			requestURL,
			requestHeaders,
			requestBody,
			expectedResponseStatusCode,
			expectedResponseHeaders,
			expectedResponseBody
		}) => {
			if (typeof expectedResponseStatusCode === 'string' && expectedResponseStatusCode.length > 0) {
				expectedResponseStatusCode = parseInt(expectedResponseStatusCode);
			} else {
				expectedResponseStatusCode = null;
			}
			return await postJSON(this.getPath('/api-sender'), {
				name: name,
				apiKey: apiKey,
				companyID: companyID,
				customField1: customField1,
				customField2: customField2,
				customField3: customField3,
				customField4: customField4,
				oauthProviderID: oauthProviderID,
				requestMethod: requestMethod,
				requestURL: requestURL,
				requestHeaders: requestHeaders,
				requestBody: requestBody,
				expectedResponseStatusCode: expectedResponseStatusCode,
				expectedResponseHeaders: expectedResponseHeaders,
				expectedResponseBody: expectedResponseBody
			});
		},

		/**
		 * Update an API sender.
		 *
		 * @param {Object} sender
		 * @param {string} sender.id
		 * @param {string} sender.name
		 * @param {string} sender.apiKey
		 * @param {string} sender.companyID
		 * @param {string} sender.customField1
		 * @param {string} sender.customField2
		 * @param {string} sender.customField3
		 * @param {string} sender.customField4
		 * @param {string} sender.oauthProviderID
		 * @param {string} sender.requestMethod
		 * @param {string} sender.requestURL
		 * @param {APISenderHeader[]} sender.requestHeaders
		 * @param {string} sender.requestBody
		 * @param {string|number} sender.expectedResponseStatusCode
		 * @param {APISenderHeader[]} sender.expectedResponseHeaders
		 * @param {string} sender.expectedResponseBody
		 */
		update: async ({
			id,
			name,
			apiKey,
			companyID,
			customField1,
			customField2,
			customField3,
			customField4,
			oauthProviderID,
			requestMethod,
			requestURL,
			requestHeaders,
			requestBody,
			expectedResponseStatusCode,
			expectedResponseHeaders,
			expectedResponseBody
		}) => {
			if (typeof expectedResponseStatusCode === 'string' && expectedResponseStatusCode.length > 0) {
				expectedResponseStatusCode = parseInt(expectedResponseStatusCode);
			} else if (typeof expectedResponseStatusCode === 'number') {
				// noop
			} else {
				expectedResponseStatusCode = null;
			}

			return await patchJSON(this.getPath(`/api-sender/${id}`), {
				name: name,
				apiKey: apiKey,
				companyID: companyID,
				customField1: customField1,
				customField2: customField2,
				customField3: customField3,
				customField4: customField4,
				oauthProviderID: oauthProviderID,
				requestMethod: requestMethod,
				requestURL: requestURL,
				requestHeaders: requestHeaders,
				requestBody: requestBody,
				expectedResponseStatusCode: expectedResponseStatusCode,
				expectedResponseHeaders: expectedResponseHeaders,
				expectedResponseBody: expectedResponseBody
			});
		},

		/**
		 * Get all API senders using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/api-sender?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get all overview API senders using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllOverview: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/api-sender/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get an API sender by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/api-sender/${id}`));
		},

		/**
		 * Delete an API sender by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/api-sender/${id}`));
		},

		/**
		 * Send a test request to an API sender.
		 * @param {string} id
		 * @param {object} [values] optional test values, empty fields use defaults
		 * @returns {Promise<ApiResponse>}
		 */
		test: async (id, values = {}) => {
			return await postJSON(this.getPath(`/api-sender/${id}/test`), values);
		}
	};

	/**
	 * log is the API for log related operations.
	 */
	allowDeny = {
		/**
		 * Create a new allowdeny list.
		 *
		 * @param {Object} allowdeny
		 * @param {string} allowdeny.name
		 * @param {string} allowdeny.cidrs
		 * @param {string} allowdeny.ja4Fingerprints
		 * @param {string} allowdeny.countryCodes
		 * @param {string} allowdeny.asns
		 * @param {string} allowdeny.headers
		 * @param {boolean} allowdeny.allowed
		 * @param {string} allowdeny.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			name,
			cidrs,
			ja4Fingerprints,
			countryCodes,
			asns,
			headers,
			allowed,
			companyID
		}) => {
			return await postJSON(this.getPath('/allow-deny'), {
				name: name,
				cidrs: cidrs,
				ja4Fingerprints: ja4Fingerprints,
				countryCodes: countryCodes,
				asns: asns,
				headers: headers,
				allowed: allowed,
				companyID: companyID
			});
		},

		/**
		 * GetAll allowdeny list.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/allow-deny?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * GetAllOverview gets allowdeny list without cidrs.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllOverview: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/allow-deny/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Get an allowdeny list by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/allow-deny/${id}`));
		},

		/**
		 * Update an allowdeny list.
		 *
		 * @param {Object} allowdeny
		 * @param {string} allowdeny.id
		 * @param {string} allowdeny.name
		 * @param {string} allowdeny.cidrs
		 * @param {string} allowdeny.ja4Fingerprints
		 * @param {string} allowdeny.countryCodes
		 * @param {string} allowdeny.headers
		 * @param {string} allowdeny.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({
			id,
			name,
			cidrs,
			ja4Fingerprints,
			countryCodes,
			asns,
			headers,
			companyID
		}) => {
			return await patchJSON(this.getPath(`/allow-deny/${id}`), {
				name: name,
				cidrs: cidrs,
				ja4Fingerprints: ja4Fingerprints,
				countryCodes: countryCodes,
				asns: asns,
				headers: headers,
				companyID: companyID
			});
		},

		/**
		 * Delete an allowdeny list by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/allow-deny/${id}`));
		}
	};

	/**
	 * geoip is the API for GeoIP related operations.
	 */
	geoip = {
		/**
		 * Get GeoIP metadata including available country codes.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		getMetadata: async () => {
			return await getJSON(this.getPath('/geoip/metadata'));
		}
	};

	/**
	 * ipdata is the API for the downloadable country and ASN data packages.
	 */
	ipdata = {
		/**
		 * Get the state of both data packages, including whether an update is
		 * available.
		 *
		 * @returns {Promise<ApiResponse>}
		 */
		status: async () => {
			return await getJSON(this.getPath('/ipdata/status'));
		},

		/**
		 * Download and install a package.
		 *
		 * @param {string} kind - "geoip" or "asn"
		 * @returns {Promise<ApiResponse>}
		 */
		download: async (kind) => {
			return await postJSON(this.getPath(`/ipdata/package/${kind}/download`), {});
		},

		/**
		 * Remove an installed package.
		 *
		 * @param {string} kind - "geoip" or "asn"
		 * @returns {Promise<ApiResponse>}
		 */
		remove: async (kind) => {
			return await deleteJSON(this.getPath(`/ipdata/package/${kind}`));
		},

		/**
		 * Search ASNs by number, name or handle for the filter typeahead.
		 *
		 * @param {string} query
		 * @param {number} [limit]
		 * @returns {Promise<ApiResponse>}
		 */
		searchASN: async (query, limit = 25) => {
			return await getJSON(
				this.getPath(`/ipdata/asn/search?q=${encodeURIComponent(query)}&limit=${limit}`)
			);
		},

		/**
		 * Look up the autonomous systems that announce the given IP address.
		 *
		 * @param {string} ip
		 * @returns {Promise<ApiResponse>}
		 */
		lookupASN: async (ip) => {
			return await getJSON(this.getPath(`/ipdata/asn/lookup?ip=${encodeURIComponent(ip)}`));
		},

		/**
		 * Resolve configured ASN numbers to their details. ASNs absent from the
		 * dataset are left out of the result so the UI can flag them.
		 *
		 * @param {string[]} asns
		 * @returns {Promise<ApiResponse>}
		 */
		resolveASN: async (asns) => {
			return await postJSON(this.getPath('/ipdata/asn/resolve'), { asns });
		}
	};

	/**
	 * webhook is the API for web hook related operations.
	 */
	webhook = {
		/**
		 * Create a new webhook.
		 *
		 * @param {Object} webhook
		 * @param {string} webhook.name
		 * @param {string} webhook.url
		 * @param {string} [webhook.secret]
		 * @param {string} [webhook.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({ name, url, secret, companyID }) => {
			return await postJSON(this.getPath('/webhook'), {
				name: name,
				url: url,
				secret: secret,
				companyID: companyID
			});
		},

		/**
		 * GetAll webhooks.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/webhook?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get a webhook by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/webhook/${id}`));
		},

		/**
		 * Update a webhook.
		 *
		 * @param {Object} webhook
		 * @param {string} webhook.id
		 * @param {string} webhook.name
		 * @param {string} webhook.url
		 * @param {string} webhook.secret
		 * @param {string} webhook.companyID
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({ id, name, url, secret, companyID }) => {
			return await patchJSON(this.getPath(`/webhook/${id}`), {
				name: name,
				url: url,
				secret: secret,
				companyID: companyID
			});
		},

		/**
		 * Delete a webhook by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/webhook/${id}`));
		},

		/**
		 * Test a webhook.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		test: async (id) => {
			return await postJSON(this.getPath(`/webhook/${id}/test`));
		}
	};

	/**
	 * script is the API for script related operations.
	 * Scripts attach to a campaign like webhooks but run a script.
	 */
	script = {
		/**
		 * Create a new script.
		 *
		 * @param {Object} script
		 * @param {string} script.name
		 * @param {string} script.script
		 * @param {string} [script.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({ name, script, companyID }) => {
			return await postJSON(this.getPath('/script'), {
				name: name,
				script: script,
				// send null (global scope) rather than an empty string, which the
				// backend would try to parse as a UUID
				companyID: companyID || null
			});
		},

		/**
		 * GetAll scripts.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/script?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get a script by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/script/${id}`));
		},

		/**
		 * Update a script.
		 *
		 * @param {Object} script
		 * @param {string} script.id
		 * @param {string} script.name
		 * @param {string} script.script
		 * @param {string} [script.companyID]
		 * @returns {Promise<ApiResponse>}
		 */
		update: async ({ id, name, script, companyID }) => {
			return await patchJSON(this.getPath(`/script/${id}`), {
				name: name,
				script: script,
				companyID: companyID || null
			});
		},

		/**
		 * Delete a script by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/script/${id}`));
		},

		/**
		 * Test-run a script against a simulated campaign event. Captures what the
		 * script does (logs, info/emitEvent, fetches, errors) without touching a
		 * campaign.
		 *
		 * @param {Object} args
		 * @param {string} args.script
		 * @param {Object} args.event
		 * @returns {Promise<ApiResponse>}
		 */
		test: async ({ script, event }) => {
			return await postJSON(this.getPath('/script/test'), { script, event });
		}
	};

	/**
	 * identifier is for campaign identifiers, ala. 'rid' in gophish
	 */
	identifier = {
		/**
		 * @param {TableURLParams} options
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options) => {
			return await getJSON(this.getPath(`/identifier?${appendQuery(options)}`));
		}
	};

	/**
	 * sso is for handling sso configuration
	 */
	sso = {
		/**
		 * @param {object} sso
		 * @param {string} [sso.providerType] - "entra" or "oidc"
		 * @param {string} sso.clientID
		 * @param {string} [sso.tenantID]
		 * @param {string} sso.clientSecret
		 * @param {string} sso.redirectURL
		 * @param {string} [sso.issuerURL]
		 * @param {string} [sso.scopes]
		 * @param {string} [sso.acrValues]
		 * @param {boolean} [sso.exclusiveLogin]
		 * @returns {Promise<ApiResponse>}
		 */
		upsert: async (sso) => {
			return await postJSON(this.getPath(`/sso`), sso);
		},

		isEnabled: async () => {
			return await getJSON(this.getPath(`/sso/enabled`));
		}
	};

	/**
	 * utils is for useful utils
	 */
	utils = {
		/**
		 * @param {object} qr
		 * @param {string} qr.url
		 * @param {number} qr.dotSize
		 * @returns {Promise<ApiResponse>}
		 */
		qr: async (qr) => {
			return await postJSON(this.getPath(`/qr/html`), qr);
		},

		/**
		 * Renders the QR code image of a TOTP setup URL
		 * @param {string} url - the otpauth URL
		 * @returns {Promise<{success: boolean, statusCode?: number, error?: string, data?: Blob}>} the PNG as data
		 */
		qrTOTP: async (url) => {
			const response = await fetch(this.getPath('/qr/totp'), {
				method: 'POST',
				credentials: 'same-origin',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ url })
			});
			if (!response.ok) {
				return {
					success: false,
					statusCode: response.status,
					error: 'Failed to render the QR code'
				};
			}
			return { success: true, statusCode: response.status, data: await response.blob() };
		}
	};

	version = {
		/**
		 * @returns {Promise<ApiResponse>}
		 */
		get: async () => {
			return await getJSON(this.getPath(`/version`));
		}
	};

	/**
	 * portal is the admin side API of the company portal: the global and
	 * company policy, the login host check, the company admins and the SSO
	 * config of a company.
	 */
	portal = {
		policy: {
			// path for a scope: a company id, or the global policy when companyID is null
			scopePath: (companyID) =>
				companyID ? `/company/${companyID}/portal/policy` : `/portal/policy`,
			// get the stored policy and the resolved values with their sources, as
			// { policy, resolved }; policy is null when none is stored
			get: async (companyID) => {
				return await getJSON(this.getPath(this.portal.policy.scopePath(companyID)));
			},
			// store the policy of a company or the global policy, a null field is inherited
			upsert: async (
				companyID,
				{
					enabled,
					domainID,
					useSharedHost,
					resultsDetail,
					showUpcoming,
					showEventTimes,
					showEventClient,
					showTestCampaigns,
					campaignDetails,
					viewPrograms,
					viewRecipients,
					downloadReports,
					allowListing,
					allowDenyIDs
				}
			) => {
				// the switch, the login host and the shared host choice belong to a
				// company; the global level refuses them
				const companyOnly = companyID
					? {
							enabled: enabled ?? null,
							domainID: domainID ?? null,
							useSharedHost: useSharedHost ?? null
						}
					: {};
				return await putJSON(this.getPath(this.portal.policy.scopePath(companyID)), {
					...companyOnly,
					resultsDetail: resultsDetail ?? null,
					showUpcoming: showUpcoming ?? null,
					showEventTimes: showEventTimes ?? null,
					showEventClient: showEventClient ?? null,
					showTestCampaigns: showTestCampaigns ?? null,
					campaignDetails: campaignDetails ?? null,
					viewPrograms: viewPrograms ?? null,
					viewRecipients: viewRecipients ?? null,
					downloadReports: downloadReports ?? null,
					allowListing: allowListing ?? null,
					// the network filters: null follows the level above, [] sets none
					allowDenyIDs: allowDenyIDs ?? null
				});
			},
			// remove the policy of a company or the global policy
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(this.portal.policy.scopePath(companyID)));
			}
		},

		// the shared login host: a global portal domain, or null to remove it.
		// Answers the global policy view
		sharedHost: {
			set: async (domainID) => {
				return await putJSON(this.getPath(`/portal/shared-host`), { domainID: domainID ?? null });
			}
		},

		/**
		 * domainCheck returns the shared registrable domain warning of a login
		 * host. Without a domainID the stored login host is checked.
		 *
		 * @param {string} companyID
		 * @param {string|null} [domainID]
		 * @returns {Promise<ApiResponse>}
		 */
		domainCheck: async (companyID, domainID = null) => {
			const query = domainID ? `?domainID=${encodeURIComponent(domainID)}` : '';
			return await getJSON(this.getPath(`/company/${companyID}/portal/domain-check${query}`));
		},

		admins: {
			// list the company admins of a company using pagination
			getAll: async (companyID, options) => {
				return await getJSON(
					this.getPath(`/company/${companyID}/portal/users?${appendQuery(options)}`)
				);
			},
			getByID: async (companyID, userID) => {
				return await getJSON(this.getPath(`/company/${companyID}/portal/users/${userID}`));
			},
			// create a company admin. Without a password and without ssoOnly the
			// server makes a temporary password, answered once as temporaryPassword
			create: async (companyID, { name, username, email, password, ssoOnly }) => {
				return await postJSON(this.getPath(`/company/${companyID}/portal/users`), {
					name: name,
					username: username,
					email: email,
					password: password || null,
					ssoOnly: !!ssoOnly
				});
			},
			update: async (companyID, userID, { name, username, email }) => {
				return await patchJSON(this.getPath(`/company/${companyID}/portal/users/${userID}`), {
					name: name,
					username: username,
					email: email
				});
			},
			delete: async (companyID, userID) => {
				return await deleteJSON(this.getPath(`/company/${companyID}/portal/users/${userID}`));
			},
			// set a temporary password; without one the server makes one and answers
			// it once as temporaryPassword
			resetPassword: async (companyID, userID, password = null) => {
				return await postJSON(
					this.getPath(`/company/${companyID}/portal/users/${userID}/password`),
					password ? { password } : {}
				);
			},
			resetTOTP: async (companyID, userID) => {
				return await postJSON(
					this.getPath(`/company/${companyID}/portal/users/${userID}/totp/reset`),
					{}
				);
			},
			unlock: async (companyID, userID) => {
				return await postJSON(
					this.getPath(`/company/${companyID}/portal/users/${userID}/unlock`),
					{}
				);
			},
			// list the live portal sessions of the company admin using pagination
			getSessions: async (companyID, userID, options) => {
				return await getJSON(
					this.getPath(
						`/company/${companyID}/portal/users/${userID}/sessions?${appendQuery(options)}`
					)
				);
			},
			// end every portal session of the company admin
			expireSessions: async (companyID, userID) => {
				return await postJSON(
					this.getPath(`/company/${companyID}/portal/users/${userID}/sessions/expire`),
					{}
				);
			},
			unlinkSSO: async (companyID, userID) => {
				return await postJSON(
					this.getPath(`/company/${companyID}/portal/users/${userID}/sso/unlink`),
					{}
				);
			}
		},

		sso: {
			// get the SSO config of a company as { sso, callbackURL }; sso is null
			// when none is stored and never holds the client secret
			get: async (companyID) => {
				return await getJSON(this.getPath(`/company/${companyID}/portal/sso`));
			},
			// store the SSO config of a company. A blank clientSecret keeps the
			// stored one while the preset, issuer or tenant and client id stay the
			// same; clearClientSecret removes it
			upsert: async (
				companyID,
				{
					enabled,
					preset,
					issuerURL,
					tenantID,
					clientID,
					clientSecret,
					clearClientSecret,
					scopes,
					acrValues,
					buttonLabel,
					ssoOnly,
					ssoRequireTOTP,
					emailDomains
				}
			) => {
				return await putJSON(this.getPath(`/company/${companyID}/portal/sso`), {
					enabled: !!enabled,
					preset: preset ?? 'oidc',
					issuerURL: issuerURL ?? '',
					tenantID: tenantID ?? '',
					clientID: clientID ?? '',
					clientSecret: clientSecret ?? '',
					clearClientSecret: !!clearClientSecret,
					scopes: scopes ?? '',
					acrValues: acrValues ?? '',
					buttonLabel: buttonLabel ?? '',
					ssoOnly: !!ssoOnly,
					ssoRequireTOTP: !!ssoRequireTOTP,
					// replaces the stored list, an empty list clears it
					emailDomains: emailDomains ?? []
				});
			},
			delete: async (companyID) => {
				return await deleteJSON(this.getPath(`/company/${companyID}/portal/sso`));
			},
			// run discovery against the stored config, answers { ok, issuer, error }
			test: async (companyID) => {
				return await postJSON(this.getPath(`/company/${companyID}/portal/sso/test`), {});
			}
		},

		branding: {
			// path for a scope: a company id, or the global portal branding when companyID is null
			scopePath: (companyID) =>
				companyID ? `/company/${companyID}/portal/branding` : `/portal/branding`,
			// get what a level stores and what its portal shows, as { branding, resolved }
			get: async (companyID) => {
				return await getJSON(this.getPath(this.portal.branding.scopePath(companyID)));
			},
			// store the title and accent colour of a level, null or empty inherits
			// accentColor is the login color, portalColor the color after sign in
			setText: async (companyID, { title, accentColor, portalColor }) => {
				return await putJSON(this.getPath(this.portal.branding.scopePath(companyID)), {
					title: title || null,
					accentColor: accentColor || null,
					portalColor: portalColor || null
				});
			},
			// the URL of the image a slot shows on the portal of a level, for the preview
			imageURL: (companyID, slot, version) => {
				const path = this.getPath(`${this.portal.branding.scopePath(companyID)}/image/${slot}`);
				return version ? `${path}?v=${encodeURIComponent(version)}` : path;
			},
			upload: async (companyID, slot, file) => {
				const formData = new FormData();
				formData.append('file', file);
				return await postMultipart(
					this.getPath(`${this.portal.branding.scopePath(companyID)}/image/${slot}`),
					formData
				);
			},
			// remove the image this level stores for a slot
			reset: async (companyID, slot) => {
				return await deleteReq(
					this.getPath(`${this.portal.branding.scopePath(companyID)}/image/${slot}`)
				);
			},
			setDisplay: async (companyID, slot, display) => {
				return await postJSON(
					this.getPath(`${this.portal.branding.scopePath(companyID)}/display/${slot}`),
					display
				);
			},
			// make the display of a slot inherit
			resetDisplay: async (companyID, slot) => {
				return await deleteReq(
					this.getPath(`${this.portal.branding.scopePath(companyID)}/display/${slot}`)
				);
			},
			// show or hide the login side image, null inherits
			setSideImageHidden: async (companyID, hidden) => {
				return await postJSON(
					this.getPath(`${this.portal.branding.scopePath(companyID)}/login-side-image/visibility`),
					{ hidden: hidden ?? null }
				);
			}
		}
	};

	/**
	 * branding is the API for install wide UI branding. The state and image
	 * reads are public so the login screen can render a custom logo and side
	 * image before the user is authenticated.
	 */
	branding = {
		/**
		 * @returns {Promise<ApiResponse>}
		 */
		getState: async () => {
			return await getJSON(this.getPath(`/branding`));
		},
		/**
		 * imageURL returns the public URL for a branding slot image. An optional
		 * version keeps the header and login screen in sync right after an upload
		 * by busting the browser cache.
		 * @param {string} slot
		 * @param {number|string} [version]
		 * @returns {string}
		 */
		imageURL: (slot, version) => {
			const path = this.getPath(`/branding/image/${slot}`);
			return version ? `${path}?v=${version}` : path;
		},
		/**
		 * @param {string} slot
		 * @param {File} file
		 * @returns {Promise<ApiResponse>}
		 */
		upload: async (slot, file) => {
			const formData = new FormData();
			formData.append('file', file);
			return await postMultipart(this.getPath(`/branding/image/${slot}`), formData);
		},
		/**
		 * @param {string} slot
		 * @returns {Promise<ApiResponse>}
		 */
		reset: async (slot) => {
			return await deleteReq(this.getPath(`/branding/image/${slot}`));
		},
		/**
		 * @param {boolean} hidden
		 * @returns {Promise<ApiResponse>}
		 */
		setSideImageHidden: async (hidden) => {
			return await postJSON(this.getPath(`/branding/login-side-image/visibility`), { hidden });
		},
		/**
		 * setDisplay stores how an image is fitted within its area.
		 * @param {string} slot
		 * @param {{fit:string, scale:number, background:string, positionX:string, positionY:string}} display
		 * @returns {Promise<ApiResponse>}
		 */
		setDisplay: async (slot, display) => {
			return await postJSON(this.getPath(`/branding/display/${slot}`), display);
		}
	};

	/**
	 * proxy is the API for Proxy related operations.
	 */
	proxy = {
		/**
		 * Get a Proxy by its ID.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/proxy/${id}`));
		},

		/**
		 * Get all Proxies using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/proxy?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get all Proxies overview using pagination.
		 *
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllSubset: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/proxy/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Create a new Proxy.
		 *
		 * @param {object} proxy
		 * @param {string} proxy.name
		 * @param {string} proxy.description
		 * @param {string} proxy.startURL
		 * @param {string} proxy.proxyConfig
		 * @param {string} proxy.companyID
		 * @param {string} [proxy.globalTLSKey]
		 * @param {string} [proxy.globalTLSPem]
		 * @returns {Promise<ApiResponse>}
		 */
		create: async ({
			name,
			description,
			startURL,
			proxyConfig,
			companyID,
			globalTLSKey,
			globalTLSPem
		}) => {
			return await postJSON(this.getPath('/proxy'), {
				name: name,
				description: description,
				startURL: startURL,
				proxyConfig: proxyConfig,
				companyID: companyID,
				...(globalTLSKey ? { globalTLSKey } : {}),
				...(globalTLSPem ? { globalTLSPem } : {})
			});
		},

		/**
		 * Update a Proxy.
		 *
		 * @param {string} id
		 * @param {object} proxy
		 * @param {string} proxy.name
		 * @param {string} proxy.description
		 * @param {string} proxy.startURL
		 * @param {string} proxy.proxyConfig
		 * @param {string} [proxy.globalTLSKey]
		 * @param {string} [proxy.globalTLSPem]
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, proxy) => {
			return await patchJSON(this.getPath(`/proxy/${id}`), proxy);
		},

		/**
		 * Delete a Proxy.
		 *
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/proxy/${id}`));
		}
	};

	/**
	 * remoteBrowser is the API for Remote Browser script management and test runs.
	 */
	remoteBrowser = {
		/**
		 * Get a Remote Browser by ID.
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		getByID: async (id) => {
			return await getJSON(this.getPath(`/remote-browser/${id}`));
		},

		/**
		 * Get all Remote Browsers with pagination.
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAll: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(`/remote-browser?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`)
			);
		},

		/**
		 * Get lightweight overview list.
		 * @param {TableURLParams} options
		 * @param {string|null} companyID
		 * @returns {Promise<ApiResponse>}
		 */
		getAllSubset: async (options, companyID = null) => {
			return await getJSON(
				this.getPath(
					`/remote-browser/overview?${appendQuery(options)}${this.appendCompanyQuery(companyID)}`
				)
			);
		},

		/**
		 * Create a new Remote Browser.
		 * @param {object} rb
		 * @returns {Promise<ApiResponse>}
		 */
		create: async (rb) => {
			return await postJSON(this.getPath('/remote-browser'), rb);
		},

		/**
		 * Update a Remote Browser.
		 * @param {string} id
		 * @param {object} rb
		 * @returns {Promise<ApiResponse>}
		 */
		update: async (id, rb) => {
			return await patchJSON(this.getPath(`/remote-browser/${id}`), rb);
		},

		/**
		 * Delete a Remote Browser.
		 * @param {string} id
		 * @returns {Promise<ApiResponse>}
		 */
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/remote-browser/${id}`));
		},

		/**
		 * List active live sessions (optionally filter by campaignID).
		 * @param {string|null} campaignID
		 * @returns {Promise<ApiResponse>}
		 */
		getLiveSessions: async (campaignID = null) => {
			const q = campaignID ? `?campaignID=${campaignID}` : '';
			return await getJSON(this.getPath(`/remote-browser/live${q}`));
		},

		/**
		 * Close (kill) an active live session.
		 * @param {string} crID  Campaign-recipient ID
		 * @returns {Promise<ApiResponse>}
		 */
		closeLiveSession: async (crID) => {
			return await deleteJSON(this.getPath(`/remote-browser/live/${crID}`));
		}
	};

	/**
	 * ipAllowList is the API for IP Allow List related operations.
	 */
	ipAllowList = {
		/**
		 * Get IP allow list entries for a specific proxy configuration.
		 *
		 * @param {string} proxyConfigID
		 * @returns {Promise<ApiResponse>}
		 */
		getForProxyConfig: async (proxyConfigID) => {
			return await getJSON(this.getPath(`/ip-allow-list/proxy-config/${proxyConfigID}`));
		},

		/**
		 * Clear all entries for a specific proxy configuration.
		 *
		 * @param {string} proxyConfigID
		 * @returns {Promise<ApiResponse>}
		 */
		clearForProxyConfig: async (proxyConfigID) => {
			return await deleteJSON(this.getPath(`/ip-allow-list/clear-proxy-config/${proxyConfigID}`));
		}
	};

	/**
	 * reportTemplate manages global and per-company report templates
	 */
	reportTemplate = {
		getAll: async (companyID) => {
			const params = companyID ? `?companyID=${companyID}` : '';
			return await getJSON(this.getPath(`/report-template${params}`));
		},
		getByID: async (id) => {
			return await getJSON(this.getPath(`/report-template/${id}`));
		},
		// the built in default template of a kind: simulation, training or program
		getDefault: async (kind) => {
			return await getJSON(
				this.getPath(`/report-template/default?kind=${encodeURIComponent(kind || 'simulation')}`)
			);
		},
		create: async (data) => {
			return await postJSON(this.getPath('/report-template'), data);
		},
		update: async (id, data) => {
			return await patchJSON(this.getPath(`/report-template/${id}`), data);
		},
		delete: async (id) => {
			return await deleteJSON(this.getPath(`/report-template/${id}`));
		},
		wipeBrowserCache: async () => {
			return await deleteJSON(this.getPath('/report-pdf/browser-cache'));
		},
		// renders unsaved template content with sample data to a real PDF.
		// returns the PDF as a Blob, typed as PDF whatever the response header says
		// kind picks the sample data: simulation, training or program
		previewPDF: async (content, kind) => {
			const response = await fetch(this.getPath('/report-template/preview-pdf'), {
				method: 'POST',
				credentials: 'same-origin',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ content, kind: kind || 'simulation' })
			});
			if (!response.ok) {
				let error =
					response.status === 404 ? 'PDF reports are not enabled' : 'Failed to render the PDF';
				try {
					const body = await response.json();
					if (body?.error) {
						error = body.error;
					}
				} catch (_) {
					// the error body was not JSON, keep the default message
				}
				return { success: false, statusCode: response.status, error };
			}
			const bytes = await response.arrayBuffer();
			const blob = new Blob([bytes], { type: 'application/pdf' });
			return { success: true, data: blob };
		}
	};

	/**
	 * import is for importing assets, landing pages and etc
	 */
	import = {
		import: async (fileOrFormData) => {
			if (fileOrFormData instanceof FormData) {
				return await postMultipart(this.getPath('/import'), fileOrFormData);
			} else if (fileOrFormData) {
				const formData = new FormData();
				formData.append('file', fileOrFormData);
				return await postMultipart(this.getPath('/import'), formData);
			}
		}
	};

	// tags admins give campaign templates, emails and pages. type is page, email
	// or campaigntemplate.
	resourceTag = {
		// get returns the tags of the given entity ids, by id
		get: async (type, ids) => {
			return await getJSON(
				this.getPath(`/resource-tag/${type}?ids=${ids.map(encodeURIComponent).join(',')}`)
			);
		},
		// names returns the tags in use on the type in the company context
		names: async (type, companyID = null) => {
			return await getJSON(
				this.getPath(`/resource-tag/${type}/names?${this.companyQuery(companyID)}`)
			);
		},
		// set replaces the tags of one entity
		set: async (type, id, tags) => {
			return await putJSON(this.getPath(`/resource-tag/${type}/${id}`), { tags });
		}
	};

	// the colors admins picked for tags, by tag name
	tagColor = {
		get: async () => {
			return await getJSON(this.getPath('/tag-color'));
		},
		// set stores the color of a tag, an empty color removes it
		set: async (tag, color) => {
			return await putJSON(this.getPath('/tag-color'), { tag, color });
		}
	};

	/**
	 * registry is the content registry (baitbox) consumer: connections, browse,
	 * install, updates and removal.
	 */
	registry = {
		list: async () => {
			return await getJSON(this.getPath('/registry'));
		},
		add: async (name, url, token, insecure, allowCodePackages = false) => {
			return await postJSON(this.getPath('/registry'), {
				name,
				url,
				token,
				insecure,
				allowCodePackages
			});
		},
		// the server stores allowCodePackages as sent, so pass the current value.
		updateRegistry: async (
			id,
			name,
			url,
			token,
			insecure,
			clearToken = false,
			allowCodePackages = false
		) => {
			return await patchJSON(this.getPath(`/registry/${id}`), {
				name,
				url,
				token,
				insecure,
				clearToken,
				allowCodePackages
			});
		},
		remove: async (id) => {
			return await deleteJSON(this.getPath(`/registry/${id}`));
		},
		status: async (id) => {
			return await getJSON(this.getPath(`/registry/${id}/status`));
		},
		browse: async (id) => {
			return await getJSON(this.getPath(`/registry/${id}/packages`));
		},
		inspect: async (id, namespace, name) => {
			const q = `namespace=${encodeURIComponent(namespace)}&name=${encodeURIComponent(name)}`;
			return await getJSON(this.getPath(`/registry/${id}/package?${q}`));
		},
		// installPlan lists what installing every package would install and ask
		// for. namespace limits it to one namespace. it changes nothing.
		installPlan: async (id, namespace) => {
			const q = `namespace=${encodeURIComponent(namespace || '')}`;
			return await getJSON(this.getPath(`/registry/${id}/install-plan?${q}`));
		},
		// overwriteReportTemplates lists the report template kinds the user agreed
		// the package may overwrite.
		install: async (registryId, namespace, name, variables, overwriteReportTemplates) => {
			return await postJSON(this.getPath('/registry/install'), {
				registryId,
				namespace,
				name,
				variables,
				overwriteReportTemplates: overwriteReportTemplates || []
			});
		},
		installed: async () => {
			return await getJSON(this.getPath('/installed'));
		},
		installedResources: async () => {
			return await getJSON(this.getPath('/installed/resources'));
		},
		update: async (id, variables, resolutions, overwriteReportTemplates) => {
			return await postJSON(this.getPath(`/installed/${id}/update`), {
				variables,
				resolutions,
				overwriteReportTemplates: overwriteReportTemplates || []
			});
		},
		// uninstallPreview changes nothing.
		uninstallPreview: async (id) => {
			return await getJSON(this.getPath(`/installed/${id}/uninstall-preview`));
		},
		uninstall: async (id) => {
			return await deleteJSON(this.getPath(`/installed/${id}`));
		}
	};
}
