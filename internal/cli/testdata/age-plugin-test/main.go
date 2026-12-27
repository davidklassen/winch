// Command age-plugin-test is an age plugin for the tests of winch. Its
// key and its public key each hold an X25519 key of age. It shows a
// message before it reads a secret, as a hardware key does.
package main

import (
	"os"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

type identity struct {
	p  *plugin.Plugin
	id age.Identity
}

func (i identity) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	if err := i.p.DisplayMessage("touch the key"); err != nil {
		return nil, err
	}
	return i.id.Unwrap(stanzas)
}

func main() {
	p, err := plugin.New("test")
	if err != nil {
		panic(err)
	}
	p.HandleRecipient(func(data []byte) (age.Recipient, error) {
		return age.ParseX25519Recipient(string(data))
	})
	p.HandleIdentity(func(data []byte) (age.Identity, error) {
		id, err := age.ParseX25519Identity(string(data))
		if err != nil {
			return nil, err
		}
		return identity{p, id}, nil
	})
	os.Exit(p.Main())
}
