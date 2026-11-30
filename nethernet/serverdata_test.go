package nethernet

import (
	"bytes"
	"testing"
)

func TestServerDataRoundTrip(t *testing.T) {
	in := &ServerData{
		Version:               7,
		ServerName:            "test_server",
		Protocol:              2225,
		GameVersion:           "1.26.62",
		LevelName:             "test_server",
		PlayerCount:           1,
		MaxPlayerCount:        10,
		GameType:              1,
		EditorWorld:           false,
		Hardcore:              false,
		AcceptsOnlineAuth:     true,
		AcceptsSelfSignedAuth: true,
		Nonce:                 "aa3a51ddaf9bf808",
		ConnectionType:        4,
	}

	encoded := in.Marshal()
	out, err := ParseServerData(encoded)
	if err != nil {
		t.Fatalf("ParseServerData error: %v", err)
	}

	if *out != *in {
		t.Errorf("round trip mismatch:\ngot:  %+v\nwant: %+v", *out, *in)
	}

	reencoded := out.Marshal()
	if !bytes.Equal(encoded, reencoded) {
		t.Errorf("binary mismatch:\ngot:  %x\nwant: %x", reencoded, encoded)
	}
}
