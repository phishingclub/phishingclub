package cache

import (
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
)

// EventIDByName is a map of event names to event IDs
var EventIDByName = map[string]*uuid.UUID{}

// EventNameByID is a map of event ids to names
// this is not safe before the API is up an running entirely
var EventNameByID = map[string]string{}

var isUpdateAvailable atomic.Bool

func init() {
	for _, name := range data.Events {
		EventIDByName[name] = nil
	}
	isUpdateAvailable.Store(false)
}

func SetUpdateAvailable(updateAvailable bool) {
	isUpdateAvailable.Store(updateAvailable)
}

func IsUpdateAvailable() bool {
	return isUpdateAvailable.Load()
}

// IsMoreNotableCampaignRecipientEvent returns true if newEvent is more notable than currentEvent
func IsMoreNotableCampaignRecipientEvent(newEvent, currentEvent string) bool {
	newPriority, newExists := data.CampaignEventPriority[newEvent]
	currentPriority, currentExists := data.CampaignEventPriority[currentEvent]

	// If either event doesn't exist in our priority map, treat it as lowest priority
	if !newExists || !currentExists {
		return false
	}

	return newPriority > currentPriority
}
func IsMoreNotableCampaignRecipientEventID(currentID, newID *uuid.UUID) bool {
	if currentID == nil || currentID.String() == uuid.Nil.String() {
		return true
	}
	if newID == nil {
		return false
	}

	newEventName := EventNameByID[newID.String()]
	currentEventName := EventNameByID[currentID.String()]

	return IsMoreNotableCampaignRecipientEvent(newEventName, currentEventName)
}

// GetEventPriority returns the priority for an event type id, or -1 if not found
func GetEventPriority(eventTypeID *uuid.UUID) int {
	if eventTypeID == nil {
		return -1
	}
	eventName := EventNameByID[eventTypeID.String()]
	priority, exists := data.CampaignEventPriority[eventName]
	if !exists {
		return -1
	}
	return priority
}
