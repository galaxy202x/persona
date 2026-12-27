package hooks

import (
	"encoding/json"
	"net/url"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ElicitationInteraction validates an Elicitation hook payload and populates ix.
func ElicitationInteraction(in hookwire.Input, ix *proto.Interaction) bool {
	mode := in.Mode
	if mode == "" {
		mode = "form"
	}
	if ix.MCPServerName == "" {
		return false
	}
	switch mode {
	case "form":
		var schema map[string]json.RawMessage
		if json.Unmarshal(in.RequestedSchema, &schema) != nil || stringField(schema, "type") != "object" {
			return false
		}
	case "url":
		u, err := url.Parse(in.URL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || in.ElicitationID == "" {
			return false
		}
	default:
		return false
	}
	ix.Kind, ix.Summary = proto.IxElicitation, in.Message
	ix.Elicitation = &proto.Elicitation{Mode: mode, Message: in.Message, ID: string(in.ElicitationID)}
	if mode == "form" {
		ix.Elicitation.RequestedSchema = json.RawMessage(in.RequestedSchema)
	} else {
		ix.Elicitation.URL = in.URL
	}
	return true
}
