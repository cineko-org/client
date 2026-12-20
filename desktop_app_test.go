package main

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/cineko-org/client/internal/application"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	"google.golang.org/protobuf/proto"
)

type recordingHookConfigurator struct {
	targets []*clientpb.WebhookTarget
	err     error
}

type memoryDesktopSettings struct {
	mu        sync.Mutex
	settings  *clientpb.Settings
	revision  int64
	getErr    error
	putErr    error
	conflicts int
	putCalls  int
}

func (repository *memoryDesktopSettings) GetSettings(_ context.Context, output *clientpb.Settings) (int64, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.getErr != nil {
		return 0, repository.getErr
	}
	if repository.settings == nil {
		return 0, application.ErrNotFound
	}
	proto.Reset(output)
	proto.Merge(output, repository.settings)
	return repository.revision, nil
}

func (repository *memoryDesktopSettings) PutSettings(_ context.Context, input *clientpb.Settings, expectedRevision int64) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.putCalls++
	if repository.putErr != nil {
		return repository.putErr
	}
	if repository.conflicts > 0 {
		repository.conflicts--
		repository.revision++
		if repository.settings == nil {
			repository.settings = &clientpb.Settings{}
		}
		repository.settings.SetNetwork(clientpb.NetworkSettings_builder{Direct: clientpb.DirectNetwork_builder{}.Build()}.Build())
		return application.ErrConflict
	}
	if expectedRevision != repository.revision {
		return application.ErrConflict
	}
	repository.settings = proto.CloneOf(input)
	repository.revision++
	return nil
}

func webhookTarget(id, name, rawURL, secret string, enabled bool) *clientpb.WebhookTarget {
	return clientpb.WebhookTarget_builder{
		Id: &id, Name: &name, Url: &rawURL, Secret: &secret, Enabled: &enabled,
	}.Build()
}

func TestDesktopSettingsRetryConflictWithoutLosingConcurrentFields(t *testing.T) {
	repository := &memoryDesktopSettings{conflicts: 1}
	app := newDesktopApp(nil, repository, &recordingHookConfigurator{})
	input := []*clientpb.WebhookTarget{webhookTarget("discord", "Discord", "https://discord.com/api/webhooks/1/token", "secret", true)}
	if _, err := app.saveHookSettings(input); err != nil {
		t.Fatal(err)
	}
	if repository.putCalls != 2 || repository.settings == nil || repository.settings.GetNetwork() == nil ||
		len(repository.settings.GetWebhooks()) != 1 || repository.settings.GetWebhooks()[0].GetId() != "discord" {
		t.Fatalf("conflict retry lost local settings: %s after %d writes", repository.settings, repository.putCalls)
	}
}

func (configurator *recordingHookConfigurator) Configure(targets []*clientpb.WebhookTarget) error {
	if configurator.err != nil {
		return configurator.err
	}
	configurator.targets = make([]*clientpb.WebhookTarget, 0, len(targets))
	for _, target := range targets {
		configurator.targets = append(configurator.targets, proto.CloneOf(target))
	}
	return nil
}

func TestDesktopHookSettingsBridgeUsesStrictProtoJSON(t *testing.T) {
	settings := &memoryDesktopSettings{}
	app := newDesktopApp(nil, settings, &recordingHookConfigurator{})
	inputMessage := clientpb.Settings_builder{Webhooks: []*clientpb.WebhookTarget{
		webhookTarget("discord", "Discord", "https://discord.com/api/webhooks/1/token", "secret", true),
	}}.Build()
	input, err := marshalDesktopProtoJSON(inputMessage)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := app.SaveHookSettings(input)
	if err != nil {
		t.Fatal(err)
	}
	saved := &clientpb.Settings{}
	if err := unmarshalDesktopProtoJSON(payload, saved); err != nil || len(saved.GetWebhooks()) != 1 ||
		saved.GetWebhooks()[0].GetSecret() != "" || !saved.GetWebhooks()[0].GetHasSecret() {
		t.Fatalf("saved hook settings = %s, error = %v", saved, err)
	}
	payload, err = app.GetHookSettings()
	if err != nil {
		t.Fatal(err)
	}
	reloaded := &clientpb.Settings{}
	if err := unmarshalDesktopProtoJSON(payload, reloaded); err != nil || len(reloaded.GetWebhooks()) != 1 ||
		reloaded.GetWebhooks()[0].GetSecret() != "" || !reloaded.GetWebhooks()[0].GetHasSecret() {
		t.Fatalf("reloaded hook settings = %s, error = %v", reloaded, err)
	}
	if _, err := app.SaveHookSettings(`{"unknownField":true}`); err == nil {
		t.Fatal("SaveHookSettings(unknown field) error = nil")
	}
}

func TestDesktopHookSettingsPreserveSecretsAndRejectInvalidConfiguration(t *testing.T) {
	settings := &memoryDesktopSettings{}
	hooks := &recordingHookConfigurator{}
	app := newDesktopApp(nil, settings, hooks)
	input := []*clientpb.WebhookTarget{webhookTarget("discord", "Discord", "https://discord.com/api/webhooks/1/token", "secret", true)}
	state, err := app.saveHookSettings(input)
	if err != nil || len(state) != 1 || state[0].GetSecret() != "secret" || len(hooks.targets) != 1 {
		t.Fatalf("state = %v, targets = %+v, error = %v", state, hooks.targets, err)
	}
	input[0].SetSecret("")
	state, err = app.saveHookSettings(input)
	if err != nil || state[0].GetSecret() != "secret" || hooks.targets[0].GetSecret() != "secret" {
		t.Fatalf("preserved state = %v, targets = %+v, error = %v", state, hooks.targets, err)
	}
	hooks.err = errors.New("invalid hook")
	input[0].SetName("Changed")
	if _, err := app.saveHookSettings(input); !errors.Is(err, hooks.err) {
		t.Fatalf("SaveHookSettings(invalid) error = %v", err)
	}
	hooks.err = nil
	reloaded, err := app.getHookSettings()
	if err != nil || reloaded[0].GetName() != "Discord" {
		t.Fatalf("reloaded = %v, error = %v", reloaded, err)
	}
}

func TestDesktopUserIdentity(t *testing.T) {
	app := newDesktopApp(nil, &memoryDesktopSettings{})
	app.setUserID("user-1")
	userID, err := app.GetUserID()
	if err != nil || userID != "user-1" {
		t.Fatalf("GetUserID() = %q, %v", userID, err)
	}
}
