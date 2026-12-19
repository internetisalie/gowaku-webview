package proto

const (
	ProtocolVersion uint32 = 1

	// MaxControlMessageBytes caps any single length-delimited protobuf control frame.
	MaxControlMessageBytes = 16 * 1024 * 1024

	// FrameMagic identifies a v1 binary frame header ("GWF1" little-endian).
	FrameMagic uint32 = 0x31465747

	// PixelFormatBGRA8888 is a full-frame 32-bit BGRA payload (width * height * 4 bytes).
	PixelFormatBGRA8888 uint32 = 1

	// PixelFormatDirtyBGRA8888 carries only CEF's dirty rectangles over the pipe.
	PixelFormatDirtyBGRA8888 uint32 = 2

	// PixelFormatSHMDirty carries a shared-memory slot offset + dirty rectangle list (zero pixel bytes on pipe).
	PixelFormatSHMDirty uint32 = 3

	// FrameHeaderBytes is the fixed binary header size on the frame channel.
	FrameHeaderBytes = 28
)

// TransportMode selects how the helper delivers rendered frames.
type TransportMode uint32

const (
	TransportPipeFull  TransportMode = 0
	TransportPipeDirty TransportMode = 1
	TransportSHMDirty  TransportMode = 2
)

type NavigateAction uint32

const (
	NavigateUnspecified NavigateAction = 0
	NavigateBack        NavigateAction = 1
	NavigateForward     NavigateAction = 2
	NavigateReload      NavigateAction = 3
	NavigateStop        NavigateAction = 4
)

type MouseKind uint32

const (
	MouseUnspecified MouseKind = 0
	MouseMove        MouseKind = 1
	MouseDown        MouseKind = 2
	MouseUp          MouseKind = 3
	MouseLeave       MouseKind = 4
)

type MouseButton uint32

const (
	MouseButtonLeft   MouseButton = 0
	MouseButtonMiddle MouseButton = 1
	MouseButtonRight  MouseButton = 2
)

type KeyKind uint32

const (
	KeyUnspecified KeyKind = 0
	KeyDown        KeyKind = 1
	KeyUp          KeyKind = 2
)

type ClipboardAction uint32

const (
	ClipboardUnspecified ClipboardAction = 0
	ClipboardCopy        ClipboardAction = 1
	ClipboardCut         ClipboardAction = 2
	ClipboardPaste       ClipboardAction = 3
	ClipboardSelectAll   ClipboardAction = 4
)

type IMEKind uint32

const (
	IMEUnspecified    IMEKind = 0
	IMESetComposition IMEKind = 1
	IMECommit         IMEKind = 2
	IMECancel         IMEKind = 3
)

type CursorType uint32

const (
	CursorPointer    CursorType = 0
	CursorHand       CursorType = 1
	CursorIBeam      CursorType = 2
	CursorCross      CursorType = 3
	CursorMove       CursorType = 4
	CursorEWResize   CursorType = 5
	CursorNSResize   CursorType = 6
	CursorNotAllowed CursorType = 7
	CursorWait       CursorType = 8
)

type Init struct {
	ProtocolVersion  uint32
	SizeGen          uint32
	Width            uint32
	Height           uint32
	Scale            float32
	CacheDir         string
	TransportMode    TransportMode
	SHMName          string
	SHMSize          uint32
	AppOrigin        string
	AllowScripts     bool
	AllowExternalNet bool
	AllowLocalFiles  bool
	AllowPopups      bool
	AllowDownloads   bool
	AllowedOrigins   string
	ContentSizing    bool
	AllowMessaging   bool
	MaxMessageBytes  uint32
	MessagingOrigin  string
}

type LoadURL struct {
	NavGen uint32
	URL    string
}

type LoadHTML struct {
	NavGen  uint32
	HTML    string
	BaseURL string
}

type Navigate struct {
	Action NavigateAction
}

type Resize struct {
	SizeGen uint32
	Width   uint32
	Height  uint32
	Scale   float32
}

type MouseEvent struct {
	Kind       MouseKind
	Button     MouseButton
	X          int32
	Y          int32
	Modifiers  uint32
	ClickCount int32
}

type WheelEvent struct {
	X         int32
	Y         int32
	DeltaX    int32
	DeltaY    int32
	Modifiers uint32
}

type TextEvent struct {
	Text string
}

type KeyEvent struct {
	Kind      KeyKind
	KeyCode   int32
	Modifiers uint32
}

type FocusEvent struct {
	Focused bool
}

type Close struct{}

type SetHidden struct {
	Hidden bool
}

type ClipboardEvent struct {
	Action ClipboardAction
}

type IMEEvent struct {
	Kind IMEKind
	Text string
}

type ResourceResponse struct {
	RequestID  uint64
	StatusCode int32
	MIMEType   string
	Body       []byte
}

type HostAppMessage struct {
	NavGen  uint32
	Origin  string
	Channel string
	Payload []byte
}

// HostMessage is a oneof envelope sent from the Go host to the native helper.
type HostMessage struct {
	Init             *Init
	LoadURL          *LoadURL
	LoadHTML         *LoadHTML
	Navigate         *Navigate
	Resize           *Resize
	Mouse            *MouseEvent
	Wheel            *WheelEvent
	Text             *TextEvent
	Key              *KeyEvent
	Focus            *FocusEvent
	Close            *Close
	SetHidden        *SetHidden
	Clipboard        *ClipboardEvent
	IME              *IMEEvent
	ResourceResponse *ResourceResponse
	AppMessage       *HostAppMessage
}

type Hello struct {
	ProtocolVersion uint32
	CEFVersion      string
}

type Ready struct{}

type TitleEvent struct {
	Title string
}

type LoadingEvent struct {
	Loading      bool
	CanGoBack    bool
	CanGoForward bool
}

type NavigatedEvent struct {
	NavGen uint32
	URL    string
}

type LoadErrorEvent struct {
	NavGen    uint32
	ErrorCode int32
	ErrorText string
	FailedURL string
}

type ClosedEvent struct{}

type FatalEvent struct {
	Code    int32
	Message string
}

type CursorEvent struct {
	Cursor CursorType
}

type ResourceRequest struct {
	RequestID uint64
	Method    string
	URL       string
}

type ResourceCancel struct {
	RequestID uint64
}

type ContentSizeEvent struct {
	ContentHeight uint32
	ScrollHeight  uint32
	ClientHeight  uint32
	ScrollTop     uint32
	Width         uint32
}

type PageAppMessage struct {
	NavGen  uint32
	Origin  string
	Channel string
	Payload []byte
}

// HelperMessage is a oneof envelope sent from the native helper to the Go host.
type HelperMessage struct {
	Hello           *Hello
	Ready           *Ready
	Title           *TitleEvent
	Loading         *LoadingEvent
	Navigated       *NavigatedEvent
	LoadError       *LoadErrorEvent
	Closed          *ClosedEvent
	Fatal           *FatalEvent
	Cursor          *CursorEvent
	ResourceRequest *ResourceRequest
	ResourceCancel  *ResourceCancel
	ContentSize     *ContentSizeEvent
	AppMessage      *PageAppMessage
}
