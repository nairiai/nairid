package usecases

import (
	"testing"

	"nairid/clients"
)

func TestARepoNameIsOnGitHub(t *testing.T) {
	name, err := ParseRepoName("github.com/Acme/API")
	if err != nil {
		t.Fatal(err)
	}
	if got := name.Address(); got != (clients.RepoAddress{Kind: clients.RepoKindOther, Host: "github.com", Path: "Acme/API"}) {
		t.Errorf("Address() = %+v", got)
	}
}
