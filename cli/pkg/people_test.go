package pkg

import (
	"bytes"
	"encoding/json"
	"testing"

	eCrypto "github.com/ente/cli/internal/crypto"
)

func TestEntityEncryptionRoundTrip(t *testing.T) {
	key := eCrypto.NewStreamKey()
	plain := []byte(`{"name":"A","assigned":[{"id":"cluster_x","faces":["123_00100_00200_00300_00400"]}]}`)
	enc, header, err := encryptEntity(plain, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decryptEntity(enc, header, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip mismatch: %s", got)
	}
	if _, err := decryptEntity(enc, header, eCrypto.NewStreamKey()); err == nil {
		t.Fatal("decryption with wrong key succeeded")
	}
}

func TestSecretBoxSealOpen(t *testing.T) {
	master := eCrypto.NewStreamKey()
	entityKey := eCrypto.NewStreamKey()
	cipher, nonce, err := eCrypto.SecretBoxSeal(entityKey, master)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := eCrypto.SecretBoxOpen(cipher, nonce, master)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(opened, entityKey) {
		t.Fatal("secretbox round trip mismatch")
	}
}

func TestPrepareImportedPerson(t *testing.T) {
	in := json.RawMessage(`{"name":"A","email":"a@example.com","userID":42,"manuallyAssigned":[9007199254740993],"futureField":{"x":1}}`)

	out, err := prepareImportedPerson(in, false)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["email"]; ok {
		t.Error("email not stripped")
	}
	if _, ok := m["userID"]; ok {
		t.Error("userID not stripped")
	}
	if string(m["manuallyAssigned"]) != "[9007199254740993]" {
		t.Errorf("large file ID not preserved exactly: %s", m["manuallyAssigned"])
	}
	if _, ok := m["futureField"]; !ok {
		t.Error("unknown field dropped")
	}

	kept, err := prepareImportedPerson(in, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(kept, []byte(`"email":"a@example.com"`)) {
		t.Error("email dropped despite keepContactLinks")
	}
}

func TestAnalyzePeople(t *testing.T) {
	people := []ExportedPerson{
		{ID: "cgroup_a", Data: json.RawMessage(`{"name":"Anna","assigned":[
			{"id":"c1","faces":["100_00100_00100_00200_00200","100_00500_00500_00600_00600","200_00100_00100_00200_00200"]},
			{"id":"c2","faces":["300_00100_00100_00200_00200","300_00100_00100_00200_00200"]}]}`)},
		{ID: "cgroup_b", Data: json.RawMessage(`{"name":" ","isHidden":true,"assigned":[
			{"id":"c3","faces":["200_00100_00100_00200_00200","400_0_0_1_1","garbage"]}]}`)},
	}
	r := analyzePeople(people)

	if len(r.Unnamed) != 1 || r.Unnamed[0].Person.ID != "cgroup_b" || !r.Unnamed[0].Person.Hidden {
		t.Fatalf("unnamed: %+v", r.Unnamed)
	}
	if got := r.Unnamed[0].FileIDs; len(got) != 2 || got[0] != 200 || got[1] != 400 {
		t.Errorf("unnamed file IDs: %v", got)
	}
	// File 300 lists the same face twice: that is not two faces.
	if len(r.Duplicates) != 1 || r.Duplicates[0].FileID != 100 || len(r.Duplicates[0].FaceIDs) != 2 {
		t.Errorf("duplicates: %+v", r.Duplicates)
	}
	if len(r.SharedFaces) != 1 || r.SharedFaces[0].FaceID != "200_00100_00100_00200_00200" || len(r.SharedFaces[0].People) != 2 {
		t.Errorf("shared faces: %+v", r.SharedFaces)
	}
	if len(r.InvalidFaces) != 1 || r.InvalidFaces[0] != "garbage" {
		t.Errorf("invalid faces: %v", r.InvalidFaces)
	}
}
