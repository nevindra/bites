package bad

import (
	"context"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

type OldTitle string

func (OldTitle) Length() (int, int) { return 1, 80 } // want retired-method "validate:\"min=N,max=M\""

type OldPort int

func (OldPort) Range() (int, int) { return 1, 65535 } // want retired-method "validate:\"min=N,max=M\""

type OldTags []string

func (OldTags) Items() (int, int) { return 1, 10 } // want retired-method "validate:\"min=N,max=M\""
func (OldTags) Unique() bool      { return true }  // want retired-method "validate:\"unique\""

type OldLabels map[string]string

func (OldLabels) Members() (int, int) { return 0, 5 } // want retired-method "validate:\"min=N,max=M\""

type OldPrice float64

func (OldPrice) MultipleOf() float64   { return 0.01 } // want retired-method "validate:\"multipleof=N\""
func (OldPrice) ExclusiveMin() float64 { return 0 }    // want retired-method "validate:\"gt=N\""
func (OldPrice) ExclusiveMax() float64 { return 1000 } // want retired-method "validate:\"lt=N\""

type OldSlug string

func (OldSlug) Pattern() string { return "^[a-z-]+$" } // want retired-method "pattern:"

type OldEmail string

func (OldEmail) Format() string   { return "email" }          // want retired-method "validate format tag"
func (OldEmail) Example() OldEmail { return "ada@example.com" } // want retired-method "example:"

type OldStatus string

func (OldStatus) Values() []string { return []string{"draft", "sent"} } // want retired-method "validate:\"oneof=...\""

type OldChecked string

func (OldChecked) Check() error { return nil } // want retired-method "remove Check"

type OldBody struct {
	Title   OldTitle
	Tags    OldTags
	Labels  OldLabels
	Price   OldPrice
	Slug    OldSlug
	Email   OldEmail
	Status  OldStatus
	Checked OldChecked
}

func (OldBody) Example() OldBody { return OldBody{} } // want retired-method "example:"

type OldInput struct {
	Port OldPort `query:"port"`
	Body OldBody
}

func (OldInput) Defaults() map[string]string  { return map[string]string{"Port": "80"} }   // want retired-method "default:"
func (OldInput) WireNames() map[string]string { return map[string]string{"Port": "p"} }    // want retired-method "json:"

type OldOut struct {
	Title OldTitle
}

type OldRelayRef struct{ ID string }
type OldRelaySaid struct{ Text string }

type OldWSFrame struct {
	Said bites.Opt[OldRelaySaid]
	Ref  bites.Opt[OldRelayRef]
}

func (OldWSFrame) Discriminator() string { return "type" }
func (OldWSFrame) ServerOnly() []string  { return []string{"Ref"} } // want retired-method "validate:\"readonly\""

type OldWSInMsg struct {
	Body OldTitle
}

type OldTopicEvent struct {
	Said bites.Opt[OldRelaySaid]
	Ref  bites.Opt[OldRelayRef]
}

func (OldTopicEvent) Discriminator() string { return "type" }
func (OldTopicEvent) ServerOnly() []string  { return []string{"Ref"} } // want retired-method "validate:\"readonly\""

func retiredHandler(ctx context.Context, in OldInput) (bites.Created[OldOut], error) {
	return bites.NewCreated(OldOut{}, "/x"), nil
}

func retiredWS(ctx context.Context, in struct{}, s *bites.Socket[OldWSFrame]) (bites.Inbox[OldWSInMsg], error) {
	return bites.Inbox[OldWSInMsg]{}, nil
}

func retiredRoutes(app *bites.App) {
	app.Public().Post("/retired", retiredHandler)
	app.Public().WebSocket("/retired/ws", retiredWS)
	_ = realtime.NewTopics[OldTopicEvent]("events", realtime.NewLocalBroker(), realtime.TopicsOptions[OldTopicEvent]{})
}
