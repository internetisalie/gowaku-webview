package proto

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/VictoriaMetrics/easyproto"
)

// MarshalHost encodes a HostMessage into protobuf wire format.
func MarshalHost(dst []byte, msg *HostMessage) []byte {
	var m easyproto.Marshaler
	mm := m.MessageMarshaler()
	switch {
	case msg.Init != nil:
		sub := mm.AppendMessage(1)
		if msg.Init.ProtocolVersion != 0 {
			sub.AppendUint32(1, msg.Init.ProtocolVersion)
		}
		if msg.Init.SizeGen != 0 {
			sub.AppendUint32(2, msg.Init.SizeGen)
		}
		if msg.Init.Width != 0 {
			sub.AppendUint32(3, msg.Init.Width)
		}
		if msg.Init.Height != 0 {
			sub.AppendUint32(4, msg.Init.Height)
		}
		if msg.Init.Scale != 0 {
			sub.AppendFloat(5, msg.Init.Scale)
		}
		if msg.Init.CacheDir != "" {
			sub.AppendString(6, msg.Init.CacheDir)
		}
		if msg.Init.TransportMode != 0 {
			sub.AppendUint32(7, uint32(msg.Init.TransportMode))
		}
		if msg.Init.SHMName != "" {
			sub.AppendString(8, msg.Init.SHMName)
		}
		if msg.Init.SHMSize != 0 {
			sub.AppendUint32(9, msg.Init.SHMSize)
		}
		if msg.Init.AppOrigin != "" {
			sub.AppendString(10, msg.Init.AppOrigin)
		}
		if msg.Init.AllowScripts {
			sub.AppendBool(11, true)
		}
		if msg.Init.AllowExternalNet {
			sub.AppendBool(12, true)
		}
		if msg.Init.AllowLocalFiles {
			sub.AppendBool(13, true)
		}
		if msg.Init.AllowPopups {
			sub.AppendBool(14, true)
		}
		if msg.Init.AllowDownloads {
			sub.AppendBool(15, true)
		}
		if msg.Init.AllowedOrigins != "" {
			sub.AppendString(16, msg.Init.AllowedOrigins)
		}
		if msg.Init.ContentSizing {
			sub.AppendBool(17, true)
		}
		if msg.Init.AllowMessaging {
			sub.AppendBool(18, true)
		}
		if msg.Init.MaxMessageBytes != 0 {
			sub.AppendUint32(19, msg.Init.MaxMessageBytes)
		}
		if msg.Init.MessagingOrigin != "" {
			sub.AppendString(20, msg.Init.MessagingOrigin)
		}
	case msg.LoadURL != nil:
		sub := mm.AppendMessage(2)
		if msg.LoadURL.NavGen != 0 {
			sub.AppendUint32(1, msg.LoadURL.NavGen)
		}
		if msg.LoadURL.URL != "" {
			sub.AppendString(2, msg.LoadURL.URL)
		}
	case msg.LoadHTML != nil:
		sub := mm.AppendMessage(3)
		if msg.LoadHTML.NavGen != 0 {
			sub.AppendUint32(1, msg.LoadHTML.NavGen)
		}
		if msg.LoadHTML.HTML != "" {
			sub.AppendString(2, msg.LoadHTML.HTML)
		}
		if msg.LoadHTML.BaseURL != "" {
			sub.AppendString(3, msg.LoadHTML.BaseURL)
		}
	case msg.Navigate != nil:
		sub := mm.AppendMessage(4)
		if msg.Navigate.Action != 0 {
			sub.AppendUint32(1, uint32(msg.Navigate.Action))
		}
	case msg.Resize != nil:
		sub := mm.AppendMessage(5)
		if msg.Resize.SizeGen != 0 {
			sub.AppendUint32(1, msg.Resize.SizeGen)
		}
		if msg.Resize.Width != 0 {
			sub.AppendUint32(2, msg.Resize.Width)
		}
		if msg.Resize.Height != 0 {
			sub.AppendUint32(3, msg.Resize.Height)
		}
		if msg.Resize.Scale != 0 {
			sub.AppendFloat(4, msg.Resize.Scale)
		}
	case msg.Mouse != nil:
		sub := mm.AppendMessage(6)
		if msg.Mouse.Kind != 0 {
			sub.AppendUint32(1, uint32(msg.Mouse.Kind))
		}
		if msg.Mouse.Button != 0 {
			sub.AppendUint32(2, uint32(msg.Mouse.Button))
		}
		if msg.Mouse.X != 0 {
			sub.AppendInt32(3, msg.Mouse.X)
		}
		if msg.Mouse.Y != 0 {
			sub.AppendInt32(4, msg.Mouse.Y)
		}
		if msg.Mouse.Modifiers != 0 {
			sub.AppendUint32(5, msg.Mouse.Modifiers)
		}
		if msg.Mouse.ClickCount != 0 {
			sub.AppendInt32(6, msg.Mouse.ClickCount)
		}
	case msg.Wheel != nil:
		sub := mm.AppendMessage(7)
		if msg.Wheel.X != 0 {
			sub.AppendInt32(1, msg.Wheel.X)
		}
		if msg.Wheel.Y != 0 {
			sub.AppendInt32(2, msg.Wheel.Y)
		}
		if msg.Wheel.DeltaX != 0 {
			sub.AppendInt32(3, msg.Wheel.DeltaX)
		}
		if msg.Wheel.DeltaY != 0 {
			sub.AppendInt32(4, msg.Wheel.DeltaY)
		}
		if msg.Wheel.Modifiers != 0 {
			sub.AppendUint32(5, msg.Wheel.Modifiers)
		}
	case msg.Text != nil:
		sub := mm.AppendMessage(8)
		if msg.Text.Text != "" {
			sub.AppendString(1, msg.Text.Text)
		}
	case msg.Key != nil:
		sub := mm.AppendMessage(9)
		if msg.Key.Kind != 0 {
			sub.AppendUint32(1, uint32(msg.Key.Kind))
		}
		if msg.Key.KeyCode != 0 {
			sub.AppendInt32(2, msg.Key.KeyCode)
		}
		if msg.Key.Modifiers != 0 {
			sub.AppendUint32(3, msg.Key.Modifiers)
		}
	case msg.Focus != nil:
		sub := mm.AppendMessage(10)
		if msg.Focus.Focused {
			sub.AppendBool(1, true)
		}
	case msg.Close != nil:
		_ = mm.AppendMessage(11)
	case msg.SetHidden != nil:
		sub := mm.AppendMessage(12)
		if msg.SetHidden.Hidden {
			sub.AppendBool(1, true)
		}
	case msg.Clipboard != nil:
		sub := mm.AppendMessage(13)
		if msg.Clipboard.Action != 0 {
			sub.AppendUint32(1, uint32(msg.Clipboard.Action))
		}
	case msg.IME != nil:
		sub := mm.AppendMessage(14)
		if msg.IME.Kind != 0 {
			sub.AppendUint32(1, uint32(msg.IME.Kind))
		}
		if msg.IME.Text != "" {
			sub.AppendString(2, msg.IME.Text)
		}
	case msg.ResourceResponse != nil:
		sub := mm.AppendMessage(15)
		if msg.ResourceResponse.RequestID != 0 {
			sub.AppendUint64(1, msg.ResourceResponse.RequestID)
		}
		if msg.ResourceResponse.StatusCode != 0 {
			sub.AppendInt32(2, msg.ResourceResponse.StatusCode)
		}
		if msg.ResourceResponse.MIMEType != "" {
			sub.AppendString(3, msg.ResourceResponse.MIMEType)
		}
		if len(msg.ResourceResponse.Body) > 0 {
			sub.AppendBytes(4, msg.ResourceResponse.Body)
		}
	case msg.AppMessage != nil:
		sub := mm.AppendMessage(16)
		if msg.AppMessage.NavGen != 0 {
			sub.AppendUint32(1, msg.AppMessage.NavGen)
		}
		if msg.AppMessage.Origin != "" {
			sub.AppendString(2, msg.AppMessage.Origin)
		}
		if msg.AppMessage.Channel != "" {
			sub.AppendString(3, msg.AppMessage.Channel)
		}
		if len(msg.AppMessage.Payload) > 0 {
			sub.AppendBytes(4, msg.AppMessage.Payload)
		}
	}
	return m.Marshal(dst)
}

// MarshalHelper encodes a HelperMessage into protobuf wire format (used by tests and mock helpers).
func MarshalHelper(dst []byte, msg *HelperMessage) []byte {
	var m easyproto.Marshaler
	mm := m.MessageMarshaler()
	switch {
	case msg.Hello != nil:
		sub := mm.AppendMessage(1)
		if msg.Hello.ProtocolVersion != 0 {
			sub.AppendUint32(1, msg.Hello.ProtocolVersion)
		}
		if msg.Hello.CEFVersion != "" {
			sub.AppendString(2, msg.Hello.CEFVersion)
		}
	case msg.Ready != nil:
		_ = mm.AppendMessage(2)
	case msg.Title != nil:
		sub := mm.AppendMessage(3)
		if msg.Title.Title != "" {
			sub.AppendString(1, msg.Title.Title)
		}
	case msg.Loading != nil:
		sub := mm.AppendMessage(4)
		if msg.Loading.Loading {
			sub.AppendBool(1, true)
		}
		if msg.Loading.CanGoBack {
			sub.AppendBool(2, true)
		}
		if msg.Loading.CanGoForward {
			sub.AppendBool(3, true)
		}
	case msg.Navigated != nil:
		sub := mm.AppendMessage(5)
		if msg.Navigated.NavGen != 0 {
			sub.AppendUint32(1, msg.Navigated.NavGen)
		}
		if msg.Navigated.URL != "" {
			sub.AppendString(2, msg.Navigated.URL)
		}
	case msg.LoadError != nil:
		sub := mm.AppendMessage(6)
		if msg.LoadError.NavGen != 0 {
			sub.AppendUint32(1, msg.LoadError.NavGen)
		}
		if msg.LoadError.ErrorCode != 0 {
			sub.AppendInt32(2, msg.LoadError.ErrorCode)
		}
		if msg.LoadError.ErrorText != "" {
			sub.AppendString(3, msg.LoadError.ErrorText)
		}
		if msg.LoadError.FailedURL != "" {
			sub.AppendString(4, msg.LoadError.FailedURL)
		}
	case msg.Closed != nil:
		_ = mm.AppendMessage(7)
	case msg.Fatal != nil:
		sub := mm.AppendMessage(8)
		if msg.Fatal.Code != 0 {
			sub.AppendInt32(1, msg.Fatal.Code)
		}
		if msg.Fatal.Message != "" {
			sub.AppendString(2, msg.Fatal.Message)
		}
	case msg.Cursor != nil:
		sub := mm.AppendMessage(9)
		if msg.Cursor.Cursor != 0 {
			sub.AppendUint32(1, uint32(msg.Cursor.Cursor))
		}
	case msg.ResourceRequest != nil:
		sub := mm.AppendMessage(10)
		if msg.ResourceRequest.RequestID != 0 {
			sub.AppendUint64(1, msg.ResourceRequest.RequestID)
		}
		if msg.ResourceRequest.Method != "" {
			sub.AppendString(2, msg.ResourceRequest.Method)
		}
		if msg.ResourceRequest.URL != "" {
			sub.AppendString(3, msg.ResourceRequest.URL)
		}
	case msg.ResourceCancel != nil:
		sub := mm.AppendMessage(11)
		if msg.ResourceCancel.RequestID != 0 {
			sub.AppendUint64(1, msg.ResourceCancel.RequestID)
		}
	case msg.ContentSize != nil:
		sub := mm.AppendMessage(12)
		if msg.ContentSize.ContentHeight != 0 {
			sub.AppendUint32(1, msg.ContentSize.ContentHeight)
		}
		if msg.ContentSize.ScrollHeight != 0 {
			sub.AppendUint32(2, msg.ContentSize.ScrollHeight)
		}
		if msg.ContentSize.ClientHeight != 0 {
			sub.AppendUint32(3, msg.ContentSize.ClientHeight)
		}
		if msg.ContentSize.ScrollTop != 0 {
			sub.AppendUint32(4, msg.ContentSize.ScrollTop)
		}
		if msg.ContentSize.Width != 0 {
			sub.AppendUint32(5, msg.ContentSize.Width)
		}
	case msg.AppMessage != nil:
		sub := mm.AppendMessage(13)
		if msg.AppMessage.NavGen != 0 {
			sub.AppendUint32(1, msg.AppMessage.NavGen)
		}
		if msg.AppMessage.Origin != "" {
			sub.AppendString(2, msg.AppMessage.Origin)
		}
		if msg.AppMessage.Channel != "" {
			sub.AppendString(3, msg.AppMessage.Channel)
		}
		if len(msg.AppMessage.Payload) > 0 {
			sub.AppendBytes(4, msg.AppMessage.Payload)
		}
	}
	return m.Marshal(dst)
}

// UnmarshalHelper decodes a HelperMessage from protobuf wire format.
func UnmarshalHelper(src []byte, out *HelperMessage) error {
	*out = HelperMessage{}
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return fmt.Errorf("decode helper message: %w", err)
		}
		data, ok := fc.MessageData()
		if !ok {
			continue
		}
		switch fc.FieldNum {
		case 1:
			h := &Hello{}
			if err := unmarshalHello(data, h); err != nil {
				return err
			}
			out.Hello = h
		case 2:
			out.Ready = &Ready{}
		case 3:
			t := &TitleEvent{}
			if err := unmarshalTitle(data, t); err != nil {
				return err
			}
			out.Title = t
		case 4:
			l := &LoadingEvent{}
			if err := unmarshalLoading(data, l); err != nil {
				return err
			}
			out.Loading = l
		case 5:
			n := &NavigatedEvent{}
			if err := unmarshalNavigated(data, n); err != nil {
				return err
			}
			out.Navigated = n
		case 6:
			le := &LoadErrorEvent{}
			if err := unmarshalLoadError(data, le); err != nil {
				return err
			}
			out.LoadError = le
		case 7:
			out.Closed = &ClosedEvent{}
		case 8:
			f := &FatalEvent{}
			if err := unmarshalFatal(data, f); err != nil {
				return err
			}
			out.Fatal = f
		case 9:
			c := &CursorEvent{}
			if err := unmarshalCursor(data, c); err != nil {
				return err
			}
			out.Cursor = c
		case 10:
			rr := &ResourceRequest{}
			if err := unmarshalResourceRequest(data, rr); err != nil {
				return err
			}
			out.ResourceRequest = rr
		case 11:
			rc := &ResourceCancel{}
			if err := unmarshalResourceCancel(data, rc); err != nil {
				return err
			}
			out.ResourceCancel = rc
		case 12:
			cs := &ContentSizeEvent{}
			if err := unmarshalContentSize(data, cs); err != nil {
				return err
			}
			out.ContentSize = cs
		case 13:
			am := &PageAppMessage{}
			if err := unmarshalPageAppMessage(data, am); err != nil {
				return err
			}
			out.AppMessage = am
		}
	}
	return nil
}

// UnmarshalHost decodes a HostMessage from protobuf wire format (used by tests and mock helpers).
func UnmarshalHost(src []byte, out *HostMessage) error {
	*out = HostMessage{}
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return fmt.Errorf("decode host message: %w", err)
		}
		data, ok := fc.MessageData()
		if !ok {
			continue
		}
		switch fc.FieldNum {
		case 1:
			v := &Init{}
			if err := unmarshalInit(data, v); err != nil {
				return err
			}
			out.Init = v
		case 2:
			v := &LoadURL{}
			if err := unmarshalLoadURL(data, v); err != nil {
				return err
			}
			out.LoadURL = v
		case 3:
			v := &LoadHTML{}
			if err := unmarshalLoadHTML(data, v); err != nil {
				return err
			}
			out.LoadHTML = v
		case 4:
			v := &Navigate{}
			if err := unmarshalNavigate(data, v); err != nil {
				return err
			}
			out.Navigate = v
		case 5:
			v := &Resize{}
			if err := unmarshalResize(data, v); err != nil {
				return err
			}
			out.Resize = v
		case 6:
			v := &MouseEvent{}
			if err := unmarshalMouse(data, v); err != nil {
				return err
			}
			out.Mouse = v
		case 7:
			v := &WheelEvent{}
			if err := unmarshalWheel(data, v); err != nil {
				return err
			}
			out.Wheel = v
		case 8:
			v := &TextEvent{}
			if err := unmarshalText(data, v); err != nil {
				return err
			}
			out.Text = v
		case 9:
			v := &KeyEvent{}
			if err := unmarshalKey(data, v); err != nil {
				return err
			}
			out.Key = v
		case 10:
			v := &FocusEvent{}
			if err := unmarshalFocus(data, v); err != nil {
				return err
			}
			out.Focus = v
		case 11:
			out.Close = &Close{}
		case 12:
			v := &SetHidden{}
			if err := unmarshalSetHidden(data, v); err != nil {
				return err
			}
			out.SetHidden = v
		case 13:
			v := &ClipboardEvent{}
			if err := unmarshalClipboard(data, v); err != nil {
				return err
			}
			out.Clipboard = v
		case 14:
			v := &IMEEvent{}
			if err := unmarshalIME(data, v); err != nil {
				return err
			}
			out.IME = v
		case 15:
			v := &ResourceResponse{}
			if err := unmarshalResourceResponse(data, v); err != nil {
				return err
			}
			out.ResourceResponse = v
		}
	}
	return nil
}

func unmarshalHello(src []byte, out *Hello) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.ProtocolVersion = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.CEFVersion = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalTitle(src []byte, out *TitleEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.String(); ok {
				out.Title = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalLoading(src []byte, out *LoadingEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Bool(); ok {
				out.Loading = v
			}
		case 2:
			if v, ok := fc.Bool(); ok {
				out.CanGoBack = v
			}
		case 3:
			if v, ok := fc.Bool(); ok {
				out.CanGoForward = v
			}
		}
	}
	return nil
}

func unmarshalNavigated(src []byte, out *NavigatedEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.NavGen = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.URL = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalLoadError(src []byte, out *LoadErrorEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.NavGen = v
			}
		case 2:
			if v, ok := fc.Int32(); ok {
				out.ErrorCode = v
			}
		case 3:
			if v, ok := fc.String(); ok {
				out.ErrorText = string([]byte(v))
			}
		case 4:
			if v, ok := fc.String(); ok {
				out.FailedURL = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalFatal(src []byte, out *FatalEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Int32(); ok {
				out.Code = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.Message = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalInit(src []byte, out *Init) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.ProtocolVersion = v
			}
		case 2:
			if v, ok := fc.Uint32(); ok {
				out.SizeGen = v
			}
		case 3:
			if v, ok := fc.Uint32(); ok {
				out.Width = v
			}
		case 4:
			if v, ok := fc.Uint32(); ok {
				out.Height = v
			}
		case 5:
			if v, ok := fc.Float(); ok {
				out.Scale = v
			}
		case 6:
			if v, ok := fc.String(); ok {
				out.CacheDir = string([]byte(v))
			}
		case 7:
			if v, ok := fc.Uint32(); ok {
				out.TransportMode = TransportMode(v)
			}
		case 8:
			if v, ok := fc.String(); ok {
				out.SHMName = string([]byte(v))
			}
		case 9:
			if v, ok := fc.Uint32(); ok {
				out.SHMSize = v
			}
		case 10:
			if v, ok := fc.String(); ok {
				out.AppOrigin = string([]byte(v))
			}
		case 11:
			if v, ok := fc.Bool(); ok {
				out.AllowScripts = v
			}
		case 12:
			if v, ok := fc.Bool(); ok {
				out.AllowExternalNet = v
			}
		case 13:
			if v, ok := fc.Bool(); ok {
				out.AllowLocalFiles = v
			}
		case 14:
			if v, ok := fc.Bool(); ok {
				out.AllowPopups = v
			}
		case 15:
			if v, ok := fc.Bool(); ok {
				out.AllowDownloads = v
			}
		case 16:
			if v, ok := fc.String(); ok {
				out.AllowedOrigins = string([]byte(v))
			}
		case 17:
			if v, ok := fc.Bool(); ok {
				out.ContentSizing = v
			}
		case 18:
			if v, ok := fc.Bool(); ok {
				out.AllowMessaging = v
			}
		case 19:
			if v, ok := fc.Uint32(); ok {
				out.MaxMessageBytes = v
			}
		case 20:
			if v, ok := fc.String(); ok {
				out.MessagingOrigin = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalLoadURL(src []byte, out *LoadURL) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.NavGen = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.URL = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalLoadHTML(src []byte, out *LoadHTML) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.NavGen = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.HTML = string([]byte(v))
			}
		case 3:
			if v, ok := fc.String(); ok {
				out.BaseURL = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalNavigate(src []byte, out *Navigate) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Uint32(); ok {
				out.Action = NavigateAction(v)
			}
		}
	}
	return nil
}

func unmarshalResize(src []byte, out *Resize) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.SizeGen = v
			}
		case 2:
			if v, ok := fc.Uint32(); ok {
				out.Width = v
			}
		case 3:
			if v, ok := fc.Uint32(); ok {
				out.Height = v
			}
		case 4:
			if v, ok := fc.Float(); ok {
				out.Scale = v
			}
		}
	}
	return nil
}

func unmarshalMouse(src []byte, out *MouseEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.Kind = MouseKind(v)
			}
		case 2:
			if v, ok := fc.Uint32(); ok {
				out.Button = MouseButton(v)
			}
		case 3:
			if v, ok := fc.Int32(); ok {
				out.X = v
			}
		case 4:
			if v, ok := fc.Int32(); ok {
				out.Y = v
			}
		case 5:
			if v, ok := fc.Uint32(); ok {
				out.Modifiers = v
			}
		case 6:
			if v, ok := fc.Int32(); ok {
				out.ClickCount = v
			}
		}
	}
	return nil
}

func unmarshalWheel(src []byte, out *WheelEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Int32(); ok {
				out.X = v
			}
		case 2:
			if v, ok := fc.Int32(); ok {
				out.Y = v
			}
		case 3:
			if v, ok := fc.Int32(); ok {
				out.DeltaX = v
			}
		case 4:
			if v, ok := fc.Int32(); ok {
				out.DeltaY = v
			}
		case 5:
			if v, ok := fc.Uint32(); ok {
				out.Modifiers = v
			}
		}
	}
	return nil
}

func unmarshalText(src []byte, out *TextEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.String(); ok {
				out.Text = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalKey(src []byte, out *KeyEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.Kind = KeyKind(v)
			}
		case 2:
			if v, ok := fc.Int32(); ok {
				out.KeyCode = v
			}
		case 3:
			if v, ok := fc.Uint32(); ok {
				out.Modifiers = v
			}
		}
	}
	return nil
}

func unmarshalFocus(src []byte, out *FocusEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Bool(); ok {
				out.Focused = v
			}
		}
	}
	return nil
}

func unmarshalSetHidden(src []byte, out *SetHidden) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Bool(); ok {
				out.Hidden = v
			}
		}
	}
	return nil
}

func unmarshalClipboard(src []byte, out *ClipboardEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Uint32(); ok {
				out.Action = ClipboardAction(v)
			}
		}
	}
	return nil
}

func unmarshalIME(src []byte, out *IMEEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.Kind = IMEKind(v)
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.Text = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalCursor(src []byte, out *CursorEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Uint32(); ok {
				out.Cursor = CursorType(v)
			}
		}
	}
	return nil
}

func unmarshalResourceRequest(src []byte, out *ResourceRequest) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint64(); ok {
				out.RequestID = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.Method = string([]byte(v))
			}
		case 3:
			if v, ok := fc.String(); ok {
				out.URL = string([]byte(v))
			}
		}
	}
	return nil
}

func unmarshalResourceCancel(src []byte, out *ResourceCancel) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		if fc.FieldNum == 1 {
			if v, ok := fc.Uint64(); ok {
				out.RequestID = v
			}
		}
	}
	return nil
}

func unmarshalResourceResponse(src []byte, out *ResourceResponse) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint64(); ok {
				out.RequestID = v
			}
		case 2:
			if v, ok := fc.Int32(); ok {
				out.StatusCode = v
			}
		case 3:
			if v, ok := fc.String(); ok {
				out.MIMEType = string([]byte(v))
			}
		case 4:
			if v, ok := fc.Bytes(); ok {
				out.Body = append([]byte(nil), v...)
			}
		}
	}
	return nil
}

func unmarshalContentSize(src []byte, out *ContentSizeEvent) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.ContentHeight = v
			}
		case 2:
			if v, ok := fc.Uint32(); ok {
				out.ScrollHeight = v
			}
		case 3:
			if v, ok := fc.Uint32(); ok {
				out.ClientHeight = v
			}
		case 4:
			if v, ok := fc.Uint32(); ok {
				out.ScrollTop = v
			}
		case 5:
			if v, ok := fc.Uint32(); ok {
				out.Width = v
			}
		}
	}
	return nil
}

func unmarshalPageAppMessage(src []byte, out *PageAppMessage) error {
	var fc easyproto.FieldContext
	for len(src) > 0 {
		var err error
		src, err = fc.NextField(src)
		if err != nil {
			return err
		}
		switch fc.FieldNum {
		case 1:
			if v, ok := fc.Uint32(); ok {
				out.NavGen = v
			}
		case 2:
			if v, ok := fc.String(); ok {
				out.Origin = string([]byte(v))
			}
		case 3:
			if v, ok := fc.String(); ok {
				out.Channel = string([]byte(v))
			}
		case 4:
			if v, ok := fc.Bytes(); ok {
				out.Payload = append([]byte(nil), v...)
			}
		}
	}
	return nil
}

// WriteControl writes a length-delimited protobuf control payload.
func WriteControl(w io.Writer, payload []byte) error {
	if len(payload) > MaxControlMessageBytes {
		return fmt.Errorf("control message too large: %d > %d", len(payload), MaxControlMessageBytes)
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// ReadControl reads a single length-delimited protobuf control payload.
func ReadControl(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[:])
	if n > MaxControlMessageBytes {
		return nil, fmt.Errorf("control message exceeds limit: %d > %d", n, MaxControlMessageBytes)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
