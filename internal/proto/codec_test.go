package proto

import (
	"bytes"
	"reflect"
	"testing"
)

func TestHostMessageRoundTrip(t *testing.T) {
	cases := []HostMessage{
		{Init: &Init{ProtocolVersion: ProtocolVersion, SizeGen: 1, Width: 800, Height: 600, Scale: 2.0, CacheDir: "/tmp/cache"}},
		{LoadURL: &LoadURL{NavGen: 3, URL: "https://example.com/path?q=1"}},
		{LoadHTML: &LoadHTML{NavGen: 4, HTML: "<h1>Hello</h1>", BaseURL: "https://app.local/"}},
		{Navigate: &Navigate{Action: NavigateBack}},
		{Resize: &Resize{SizeGen: 5, Width: 1024, Height: 768, Scale: 1.5}},
		{Mouse: &MouseEvent{Kind: MouseDown, Button: MouseButtonRight, X: 42, Y: 99, Modifiers: 3, ClickCount: 2}},
		{Wheel: &WheelEvent{X: 10, Y: 20, DeltaX: -15, DeltaY: 120, Modifiers: 1}},
		{Text: &TextEvent{Text: "hello 🌍"}},
		{Key: &KeyEvent{Kind: KeyDown, KeyCode: 13, Modifiers: 4}},
		{Focus: &FocusEvent{Focused: true}},
		{Close: &Close{}},
	}
	for i, want := range cases {
		var buf bytes.Buffer
		payload := MarshalHost(nil, &want)
		if err := WriteControl(&buf, payload); err != nil {
			t.Fatalf("case %d WriteControl: %v", i, err)
		}
		gotPayload, err := ReadControl(&buf)
		if err != nil {
			t.Fatalf("case %d ReadControl: %v", i, err)
		}
		var got HostMessage
		if err := UnmarshalHost(gotPayload, &got); err != nil {
			t.Fatalf("case %d UnmarshalHost: %v", i, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d mismatch:\n got: %#v\nwant: %#v", i, got, want)
		}
	}
}

func TestHelperMessageRoundTrip(t *testing.T) {
	cases := []HelperMessage{
		{Hello: &Hello{ProtocolVersion: ProtocolVersion, CEFVersion: "158.0.7"}},
		{Ready: &Ready{}},
		{Title: &TitleEvent{Title: "Example Page"}},
		{Loading: &LoadingEvent{Loading: true, CanGoBack: true, CanGoForward: false}},
		{Navigated: &NavigatedEvent{NavGen: 2, URL: "https://example.com/"}},
		{LoadError: &LoadErrorEvent{NavGen: 2, ErrorCode: -105, ErrorText: "ERR_NAME_NOT_RESOLVED", FailedURL: "https://bad.invalid/"}},
		{Closed: &ClosedEvent{}},
		{Fatal: &FatalEvent{Code: 2, Message: "cef_initialize failed"}},
	}
	for i, want := range cases {
		var buf bytes.Buffer
		payload := MarshalHelper(nil, &want)
		if err := WriteControl(&buf, payload); err != nil {
			t.Fatalf("case %d WriteControl: %v", i, err)
		}
		gotPayload, err := ReadControl(&buf)
		if err != nil {
			t.Fatalf("case %d ReadControl: %v", i, err)
		}
		var got HelperMessage
		if err := UnmarshalHelper(gotPayload, &got); err != nil {
			t.Fatalf("case %d UnmarshalHelper: %v", i, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d mismatch:\n got: %#v\nwant: %#v", i, got, want)
		}
	}
}

func TestFrameRoundTripBGRAtoRGBA(t *testing.T) {
	// 2x1 BGRA pixels: (B=10, G=20, R=30, A=255), (B=1, G=2, R=3, A=128)
	bgra := []byte{10, 20, 30, 255, 1, 2, 3, 128}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, 7, 9, 2, 1, 2.0, bgra); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	f, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if f.SizeGen != 7 || f.NavGen != 9 || f.Width != 2 || f.Height != 1 || f.Scale != 2.0 {
		t.Fatalf("unexpected header: %+v", f)
	}
	wantRGBA := []byte{30, 20, 10, 255, 3, 2, 1, 128}
	if !bytes.Equal(f.Image.Pix, wantRGBA) {
		t.Fatalf("RGBA pixels mismatch: got %v, want %v", f.Image.Pix, wantRGBA)
	}
}
