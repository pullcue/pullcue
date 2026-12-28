package slackapp

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/slack-go/slack/socketmode"

	"github.com/pullcue/pullcue/internal/chat"
)

// The payloads below are built from Slack's documentation of each request
// type, with and without a Grid organisation. Real ones are not recorded,
// because they carry triggers and response URLs.

func commandPayload(extra string) string {
	return `{"token":"verification","team_id":"T1","team_domain":"acme",` + extra +
		`"channel_id":"C1","channel_name":"general","user_id":"U1","user_name":"ann",` +
		`"command":"/pullcue","text":"connect now","api_app_id":"A1","is_enterprise_install":"false",` +
		`"response_url":"https://hooks.slack.com/commands/T1/1/RESPONSEMARKER","trigger_id":"1.2.TRIGGERMARKER"}`
}

const blockActionInView = `{"type":"block_actions",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification",
 "container":{"type":"view","view_id":"V1"},
 "trigger_id":"1.2.TRIGGERMARKER",
 "team":{"id":"T1","domain":"acme"},
 "enterprise":null,"is_enterprise_install":false,
 "view":{"id":"V1","team_id":"T1","type":"modal","callback_id":"rule_list","private_metadata":"METADATAMARKER",
   "state":{"values":{}},"hash":"h"},
 "actions":[{"action_id":"edit","block_id":"rule_3","text":{"type":"plain_text","text":"Edit"},
   "value":"VALUEMARKER","type":"button","action_ts":"1.1"}]}`

const blockActionInMessage = `{"type":"block_actions",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification",
 "container":{"type":"message","message_ts":"1.1","channel_id":"C1","is_ephemeral":true},
 "trigger_id":"1.2.TRIGGERMARKER",
 "team":{"id":"T1","domain":"acme","enterprise_id":"E1"},
 "enterprise":{"id":"E1","name":"Acme"},"is_enterprise_install":false,
 "channel":{"id":"C1","name":"general"},
 "actions":[{"type":"static_select","action_id":"mode","block_id":"b",
   "selected_option":{"text":{"type":"plain_text","text":"Thread"},"value":"thread"},"action_ts":"1.1"}]}`

func checkboxesOnHome(selected string) string {
	return `{"type":"block_actions",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification",
 "container":{"type":"view","view_id":"V3"},
 "trigger_id":"1.2.TRIGGERMARKER",
 "team":{"id":"T1","domain":"acme"},
 "enterprise":null,"is_enterprise_install":false,
 "view":{"id":"V3","team_id":"T1","type":"home","private_metadata":"","callback_id":"",
   "state":{"values":{"events":{"home_events":{"type":"checkboxes","selected_options":[` + selected + `]}}}},"hash":"h"},
 "actions":[{"type":"checkboxes","action_id":"home_events","block_id":"events",
   "selected_options":[` + selected + `],"action_ts":"1.1"}]}`
}

// checkboxesInModal is a box ticked in an input block that dispatches
// actions, in a modal whose state holds what has been entered so far.
const checkboxesInModal = `{"type":"block_actions",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification",
 "container":{"type":"view","view_id":"V4"},
 "trigger_id":"1.2.TRIGGERMARKER",
 "team":{"id":"T1","domain":"acme"},
 "enterprise":null,"is_enterprise_install":false,
 "view":{"id":"V4","team_id":"T1","type":"modal","callback_id":"subscription_form","private_metadata":"METADATAMARKER",
   "state":{"values":{
     "events":{"events":{"type":"checkboxes","selected_options":[
       {"text":{"type":"plain_text","text":"Checks fail"},"value":"checks_failed"}]}},
     "require_labels":{"require_labels":{"type":"plain_text_input","value":"VALUEMARKER"}},
     "exclude_labels":{"exclude_labels":{"type":"plain_text_input","value":null}},
     "checks":{"checks":{"type":"radio_buttons","selected_option":{"text":{"type":"plain_text","text":"All checks"},"value":"all"}}}
   }},"hash":"h"},
 "actions":[{"type":"checkboxes","action_id":"events","block_id":"events",
   "selected_options":[{"text":{"type":"plain_text","text":"Checks fail"},"value":"checks_failed"}],"action_ts":"1.1"}]}`

const blockActionInDM = `{"type":"block_actions",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification",
 "container":{"type":"message","message_ts":"1700000000.000100","channel_id":"D1","is_ephemeral":false},
 "trigger_id":"1.2.TRIGGERMARKER",
 "team":{"id":"T1","domain":"acme"},
 "enterprise":null,"is_enterprise_install":false,
 "channel":{"id":"D1","name":"directmessage"},
 "message":{"type":"message","user":"UBOT","ts":"1700000000.000100","text":"TEXTMARKER"},
 "actions":[{"action_id":"offer_subscribe","block_id":"b","text":{"type":"plain_text","text":"Subscribe"},
   "value":"VALUEMARKER","style":"primary","type":"button","action_ts":"1.1"}]}`

const blockActionNone = `{"type":"block_actions",
 "user":{"id":"U1","team_id":"T1"},"team":{"id":"T1"},"actions":[]}`

func submissionPayload(team, enterprise string) string {
	return `{"type":"view_submission","team":` + team + `,
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "api_app_id":"A1","token":"verification","trigger_id":"1.2.TRIGGERMARKER",
 "view":{"id":"V2","team_id":"T1","type":"modal","callback_id":"rule_form","private_metadata":"METADATAMARKER",
   "blocks":[
     {"type":"section","block_id":"intro","text":{"type":"mrkdwn","text":"About"}},
     {"type":"section","block_id":"org","text":{"type":"mrkdwn","text":"*Organisation*"},"accessory":{"type":"static_select","action_id":"org",
       "options":[{"text":{"type":"plain_text","text":"acme"},"value":"acme"},{"text":{"type":"plain_text","text":"globex"},"value":"globex"}]}},
     {"type":"input","block_id":"style","label":{"type":"plain_text","text":"Style"},"element":{"type":"static_select","action_id":"style",
       "options":[{"text":{"type":"plain_text","text":"Small"},"value":"small"}]}},
     {"type":"input","block_id":"repositories","label":{"type":"plain_text","text":"Repositories"},"element":{"type":"plain_text_input","action_id":"repositories"}},
     {"type":"section","block_id":"ping","text":{"type":"mrkdwn","text":"*Person*"},"accessory":{"type":"multi_users_select","action_id":"ping"}}],
   "state":{"values":{
     "repositories":{"repositories":{"type":"plain_text_input","value":"pullcue/VALUEMARKER"}},
     "team":{"team":{"type":"plain_text_input","value":null}},
     "approved":{"approved":{"type":"static_select","selected_option":{"text":{"type":"plain_text","text":"Thread"},"value":"thread"}}},
     "events":{"events":{"type":"checkboxes","selected_options":[
       {"text":{"type":"plain_text","text":"Reviews complete"},"value":"reviews_complete"},
       {"text":{"type":"plain_text","text":"Checks failed"},"value":"checks_failed"}]}},
     "none":{"none":{"type":"checkboxes","selected_options":[]}}
   }},"hash":"h"},
 "response_urls":[],"is_enterprise_install":false,"enterprise":` + enterprise + `}`
}

// suggestionPayload is a menu asking for its options, with query typed in it.
func suggestionPayload(query, enterprise string) string {
	return `{"type":"block_suggestion",
 "user":{"id":"U1","username":"ann","name":"ann","team_id":"T1"},
 "container":{"type":"view","view_id":"V2"},
 "api_app_id":"A1","token":"verification",
 "action_id":"ping_group","block_id":"ping_group","value":"` + query + `",
 "team":{"id":"T1","domain":"acme"},"enterprise":` + enterprise + `,"is_enterprise_install":false,
 "view":{"id":"V2","team_id":"T1","type":"modal","callback_id":"rule_form","private_metadata":"METADATAMARKER",
   "blocks":[{"type":"section","block_id":"ping_group","text":{"type":"mrkdwn","text":"*User group*"},
     "accessory":{"type":"multi_external_select","action_id":"ping_group","min_query_length":0}}],
   "state":{"values":{"ping_group":{"ping_group":{"type":"multi_external_select","selected_options":[]}}}},"hash":"h"}}`
}

func eventPayload(enterprise, inner string) string {
	return `{"token":"verification","team_id":"T1",` + enterprise + `"api_app_id":"A1",
 "event":` + inner + `,"type":"event_callback","event_id":"Ev1","event_time":1}`
}

const homeOpened = `{"type":"app_home_opened","user":"U1","channel":"D1","tab":"home","event_ts":"1.1"}`

func userChange(deleted bool) string {
	d := "false"
	if deleted {
		d = "true"
	}
	return `{"type":"user_change","user":{"id":"U1","team_id":"T1","name":"ann","deleted":` + d +
		`,"profile":{"display_name":"Ann"}},"cache_ts":1,"event_ts":"1.1"}`
}

func request(typ, payload string) socketmode.Request {
	return socketmode.Request{Type: typ, EnvelopeID: "env-1", Payload: json.RawMessage(payload), AcceptsResponsePayload: true}
}

var (
	workspaceUser = chat.User{Tenant: "T1", ID: "U1"}
	gridUser      = chat.User{Tenant: "E1", ID: "U1"}
)

// submissionValues, submissionSelected and submissionOptions are what
// submissionPayload's state and blocks decode to.
var (
	submissionValues = map[string]string{"repositories": "pullcue/VALUEMARKER", "team": "", "approved": "thread",
		"events": "", "none": ""}
	submissionSelected = map[string][]string{"events": {"reviews_complete", "checks_failed"}, "none": {}}
	submissionOptions  = map[string][]string{"org": {"acme", "globex"}, "style": {"small"}}
)

func TestDecode(t *testing.T) {
	tests := []struct {
		name string
		req  socketmode.Request
		want any
	}{
		{"command", request("slash_commands", commandPayload("")), Command{
			User: workspaceUser, Workspace: "T1", Channel: chat.Channel{ID: "C1"}, Name: "/pullcue", Text: "connect now", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"command on grid", request("slash_commands", commandPayload(`"enterprise_id":"E1","enterprise_name":"Acme",`)), Command{
			User: gridUser, Workspace: "T1", Channel: chat.Channel{ID: "C1"}, Name: "/pullcue", Text: "connect now", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"command in a direct message", request("slash_commands",
			strings.Replace(strings.Replace(commandPayload(""), `"C1"`, `"D1"`, 1), `"general"`, `"directmessage"`, 1)), Command{
			User: workspaceUser, Workspace: "T1", Channel: chat.Channel{ID: "D1"}, Direct: true, Name: "/pullcue", Text: "connect now", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"command in a group direct message", request("slash_commands",
			strings.Replace(strings.Replace(commandPayload(""), `"C1"`, `"G1"`, 1), `"general"`, `"mpdm-ann--bob-1"`, 1)), Command{
			User: workspaceUser, Workspace: "T1", Channel: chat.Channel{ID: "G1"}, Direct: true, Name: "/pullcue", Text: "connect now", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"command in a private channel", request("slash_commands",
			strings.Replace(strings.Replace(commandPayload(""), `"C1"`, `"G2"`, 1), `"general"`, `"privategroup"`, 1)), Command{
			User: workspaceUser, Workspace: "T1", Channel: chat.Channel{ID: "G2"}, Name: "/pullcue", Text: "connect now", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"button in a view", request("interactive", blockActionInView), Action{
			User: workspaceUser, Workspace: "T1", ViewID: "V1", PrivateMetadata: "METADATAMARKER", ActionID: "edit", Value: "VALUEMARKER", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"select in a message on grid", request("interactive", blockActionInMessage), Action{
			User: gridUser, Workspace: "T1", Channel: chat.Channel{ID: "C1"}, Message: "C1/1.1", ActionID: "mode", Value: "thread", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"button in a direct message", request("interactive", blockActionInDM), Action{
			User: workspaceUser, Workspace: "T1", Channel: chat.Channel{ID: "D1"}, Message: "D1/1700000000.000100", ActionID: "offer_subscribe",
			Value: "VALUEMARKER", Trigger: "1.2.TRIGGERMARKER",
		}},
		{"checkboxes on the home tab", request("interactive", checkboxesOnHome(
			`{"text":{"type":"plain_text","text":"Reviews complete"},"value":"reviews_complete"},`+
				`{"text":{"type":"plain_text","text":"Checks failed"},"value":"checks_failed"}`)), Action{
			User: workspaceUser, Workspace: "T1", ViewID: "V3", ActionID: "home_events", Selected: []string{"reviews_complete", "checks_failed"},
			Values: map[string]string{"events": ""}, Chosen: map[string][]string{"events": {"reviews_complete", "checks_failed"}},
			Trigger: "1.2.TRIGGERMARKER",
		}},
		{"checkboxes on the home tab, none chosen", request("interactive", checkboxesOnHome("")), Action{
			User: workspaceUser, Workspace: "T1", ViewID: "V3", ActionID: "home_events",
			Values: map[string]string{"events": ""}, Chosen: map[string][]string{"events": {}}, Trigger: "1.2.TRIGGERMARKER",
		}},
		{"checkboxes in a modal's input", request("interactive", checkboxesInModal), Action{
			User: workspaceUser, Workspace: "T1", ViewID: "V4", PrivateMetadata: "METADATAMARKER", ActionID: "events", Selected: []string{"checks_failed"},
			Values: map[string]string{"events": "", "require_labels": "VALUEMARKER", "exclude_labels": "", "checks": "all"},
			Chosen: map[string][]string{"events": {"checks_failed"}}, Trigger: "1.2.TRIGGERMARKER",
		}},
		{"submission", request("interactive", submissionPayload(`{"id":"T1","domain":"acme"}`, "null")), Submission{
			User: workspaceUser, Workspace: "T1", ViewID: "V2", CallbackID: "rule_form", PrivateMetadata: "METADATAMARKER", Trigger: "1.2.TRIGGERMARKER",
			Values:   submissionValues,
			Selected: submissionSelected,
			Options:  submissionOptions,
		}},
		{"submission on grid", request("interactive", submissionPayload(`{"id":"T1","domain":"acme","enterprise_id":"E1"}`, `{"id":"E1","name":"Acme"}`)), Submission{
			User: gridUser, Workspace: "T1", ViewID: "V2", CallbackID: "rule_form", PrivateMetadata: "METADATAMARKER", Trigger: "1.2.TRIGGERMARKER",
			Values:   submissionValues,
			Selected: submissionSelected,
			Options:  submissionOptions,
		}},
		{"submission with no team, from an org-level install", request("interactive", submissionPayload("null", `{"id":"E1","name":"Acme"}`)), Submission{
			User: gridUser, Workspace: "T1", ViewID: "V2", CallbackID: "rule_form", PrivateMetadata: "METADATAMARKER", Trigger: "1.2.TRIGGERMARKER",
			Values:   submissionValues,
			Selected: submissionSelected,
			Options:  submissionOptions,
		}},
		{"submission with no team and no enterprise", request("interactive", submissionPayload("null", "null")), Submission{
			User: workspaceUser, Workspace: "T1", ViewID: "V2", CallbackID: "rule_form", PrivateMetadata: "METADATAMARKER", Trigger: "1.2.TRIGGERMARKER",
			Values:   submissionValues,
			Selected: submissionSelected,
			Options:  submissionOptions,
		}},
		{"a menu opened", request("interactive", suggestionPayload("", "null")), Suggestion{
			User: workspaceUser, Workspace: "T1", ViewID: "V2", ActionID: "ping_group",
		}},
		{"a menu typed in, on grid", request("interactive", suggestionPayload("VALUEMARKER", `{"id":"E1","name":"Acme"}`)), Suggestion{
			User: gridUser, Workspace: "T1", ViewID: "V2", ActionID: "ping_group", Query: "VALUEMARKER",
		}},
		{"home opened", request("events_api", eventPayload("", homeOpened)), HomeOpened{User: workspaceUser, Tab: TabHome}},
		{"home opened on grid", request("events_api", eventPayload(`"enterprise_id":"E1",`, homeOpened)), HomeOpened{User: gridUser, Tab: TabHome}},
		{"messages tab opened", request("events_api", eventPayload("", strings.Replace(homeOpened, `"home"`, `"messages"`, 1))),
			HomeOpened{User: workspaceUser, Tab: TabMessages}},
		{"user deactivated", request("events_api", eventPayload("", userChange(true))), UserChange{User: workspaceUser, Handle: "@ann", Deactivated: true}},
		{"user changed on grid", request("events_api", eventPayload(`"enterprise_id":"E1",`, userChange(false))), UserChange{User: gridUser, Handle: "@ann"}},
		{"view closed is not used", request("interactive", `{"type":"view_closed","user":{"id":"U1","team_id":"T1"},"team":{"id":"T1"}}`), nil},
		{"a shortcut is not used", request("interactive", `{"type":"shortcut","user":{"id":"U1","team_id":"T1"},"team":{"id":"T1"}}`), nil},
		{"hello is not used", request("hello", `{}`), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decode(tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := []struct {
		name string
		req  socketmode.Request
	}{
		{"command that is not JSON", request("slash_commands", `not json`)},
		{"command with no user", request("slash_commands", strings.Replace(commandPayload(""), `"user_id":"U1"`, `"user_id":""`, 1))},
		{"command with no team", request("slash_commands", strings.Replace(commandPayload(""), `"team_id":"T1"`, `"team_id":""`, 1))},
		{"interaction that is not JSON", request("interactive", `[`)},
		{"block action with no action", request("interactive", blockActionNone)},
		{"submission with no user", request("interactive", strings.Replace(submissionPayload(`{"id":"T1"}`, "null"), `"id":"U1"`, `"id":""`, 1))},
		{"event of a kind PullCue is not subscribed to", request("events_api", eventPayload("", `{"type":"no_such_event"}`))},
		{"home opened with no user", request("events_api", eventPayload("", strings.Replace(homeOpened, `"U1"`, `""`, 1)))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := decode(tt.req); err == nil {
				t.Errorf("no error, got %#v", got)
			}
		})
	}
}

func TestTenant(t *testing.T) {
	tests := []struct {
		enterprise, team, want string
	}{
		{"", "T1", "T1"},
		{"E1", "T1", "E1"},
		{"E1", "", "E1"},
		{"", "", ""},
	}
	for _, tt := range tests {
		if got := tenant(tt.enterprise, tt.team); got != tt.want {
			t.Errorf("tenant(%q, %q) = %q, want %q", tt.enterprise, tt.team, got, tt.want)
		}
	}
}

func TestPingSelected(t *testing.T) {
	for _, tt := range []struct {
		name, state string
		want        []string
	}{
		{"a user", `"type":"multi_users_select","selected_users":["U7"]`, []string{"U7"}},
		{"nobody", `"type":"multi_users_select","selected_users":[]`, nil},
		{"a user group", `"type":"multi_external_select","selected_options":[{"text":{"type":"plain_text","text":"@dev"},"value":"S7"}]`, []string{"S7"}},
		{"no user group", `"type":"multi_external_select","selected_options":[]`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := strings.Replace(submissionPayload(`{"id":"T1"}`, "null"), `"team":{"team":`,
				`"ping":{"ping":{`+tt.state+`}},"team":{"team":`, 1)
			got, err := decode(request("interactive", payload))
			if err != nil {
				t.Fatal(err)
			}
			v, ok := got.(Submission).Selected["ping"]
			if !ok || !slices.Equal(v, tt.want) {
				t.Errorf("selected %q, %v; want %q", v, ok, tt.want)
			}
		})
	}
}
