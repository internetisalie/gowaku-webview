// Native CEF offscreen rendering helper for github.com/internetisalie/gowaku-webview.
// Control channel: length-delimited Protobuf (nanopb) on stdin/stdout.
// Frame channel:   28-byte GWF1 header + raw BGRA8888 pixels on fd 3.
#include "include/cef_api_hash.h"
#include "include/cef_version.h"
#include "include/capi/cef_app_capi.h"
#include "include/capi/cef_browser_capi.h"
#include "include/capi/cef_client_capi.h"
#include "include/capi/cef_command_line_capi.h"
#include "include/capi/cef_display_handler_capi.h"
#include "include/capi/cef_download_handler_capi.h"
#include "include/capi/cef_frame_capi.h"
#include "include/capi/cef_life_span_handler_capi.h"
#include "include/capi/cef_load_handler_capi.h"
#include "include/capi/cef_render_handler_capi.h"
#include "include/capi/cef_request_capi.h"
#include "include/capi/cef_request_handler_capi.h"
#include "include/capi/cef_resource_handler_capi.h"
#include "include/capi/cef_resource_request_handler_capi.h"
#include "include/capi/cef_response_capi.h"

#include "pb_decode.h"
#include "pb_encode.h"
#include "webview.pb.h"

#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <time.h>
#include <unistd.h>

#ifdef __APPLE__
#include "mac_init.h"
#endif

#define PROTOCOL_VERSION 1u
#define MAX_CONTROL_BYTES (16u * 1024u * 1024u)
#define FRAME_MAGIC 0x31465747u /* "GWF1" */
#define PIXEL_FORMAT_BGRA8888 1u
#define PIXEL_FORMAT_DIRTY_BGRA8888 2u
#define PIXEL_FORMAT_SHM_DIRTY 3u

#define TRANSPORT_PIPE_FULL 0u
#define TRANSPORT_PIPE_DIRTY 1u
#define TRANSPORT_SHM_DIRTY 2u

/* Longest a pointer event waits for the first paint at a new view size. */
#define POINTER_HOLD_MAX_MS 250u

static uint64_t mono_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000u + (uint64_t)ts.tv_nsec / 1000000u;
}

typedef struct session_s session_t;

typedef struct {
    cef_client_t base;
    session_t *sess;
} client_wrap_t;

typedef struct {
    cef_render_handler_t base;
    session_t *sess;
} render_wrap_t;

typedef struct {
    cef_display_handler_t base;
    session_t *sess;
} display_wrap_t;

typedef struct {
    cef_load_handler_t base;
    session_t *sess;
} load_wrap_t;

typedef struct {
    cef_life_span_handler_t base;
    session_t *sess;
} life_wrap_t;

typedef struct {
    cef_request_handler_t base;
    session_t *sess;
} request_wrap_t;

typedef struct {
    cef_resource_request_handler_t base;
    session_t *sess;
} res_req_wrap_t;

typedef struct {
    cef_download_handler_t base;
    session_t *sess;
} download_wrap_t;

typedef struct res_handler_s {
    cef_resource_handler_t base;
    volatile int refcount;
    session_t *sess;
    uint64_t request_id;
    cef_callback_t *open_cb;
    int status_code;
    char *mime_type;
    uint8_t *body;
    size_t body_len;
    size_t read_off;
    int ready;
    int canceled;
    struct res_handler_s *next;
} res_handler_t;

struct session_s {
    int ctrl_in_fd;
    int ctrl_out_fd;
    int frame_out_fd;
    pthread_mutex_t ctrl_out_mu;
    pthread_mutex_t res_mu;
    uint64_t next_req_id;
    res_handler_t *res_head;

    char *app_origin;
    char *allowed_origins;
    int allow_scripts;
    int allow_external_net;
    int allow_local_files;
    int allow_popups;
    int allow_downloads;
    int content_sizing;
    char sizing_prefix[32];
    int allow_messaging;
    uint32_t max_message_bytes;
    char *messaging_origin;
    char msg_token[20];
    char msg_prefix[32];
    uint32_t doc_gen;
    char *current_origin;

    uint32_t size_gen;
    uint32_t nav_gen;
    uint32_t width;
    uint32_t height;
    float scale;
    int ready;
    int closed;
    int closing;
    uint32_t transport_mode;
    uint8_t *shm_ptr;
    size_t shm_size;
    size_t shm_slot_size;
    uint32_t shm_slot_idx;
    uint32_t last_painted_size_gen;
    int hidden;
    /* Set by a resize, cleared by the first paint at the new size. Chromium drops
     * pointer events that arrive between a resize and that paint, so mouse and wheel
     * messages, and every message after them to keep order, wait for it. */
    int pointer_hold;
    uint64_t pointer_hold_until_ms;

    cef_app_t app;
    client_wrap_t client;
    render_wrap_t render;
    display_wrap_t display;
    load_wrap_t load;
    life_wrap_t life;
    request_wrap_t req_handler;
    res_req_wrap_t res_req_handler;
    download_wrap_t dl_handler;

    cef_browser_t *browser;
    cef_browser_host_t *host;
};

static int write_all(int fd, const void *buf, size_t len) {
    const uint8_t *p = (const uint8_t *)buf;
    while (len > 0) {
        ssize_t n = write(fd, p, len);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) return -1;
        p += (size_t)n;
        len -= (size_t)n;
    }
    return 0;
}

static int read_all_blocking(int fd, void *buf, size_t len) {
    uint8_t *p = (uint8_t *)buf;
    while (len > 0) {
        ssize_t n = read(fd, p, len);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) return -1;
        p += (size_t)n;
        len -= (size_t)n;
    }
    return 0;
}

static int send_helper_msg(session_t *s, const gowaku_webview_v1_HelperMessage *msg) {
    size_t encoded_size = 0;
    if (!pb_get_encoded_size(&encoded_size, gowaku_webview_v1_HelperMessage_fields, msg)) {
        return -1;
    }
    if (encoded_size > MAX_CONTROL_BYTES) {
        return -1;
    }
    uint8_t *buf = (uint8_t *)malloc(4 + encoded_size);
    if (!buf) return -1;

    uint32_t len32 = (uint32_t)encoded_size;
    buf[0] = (uint8_t)(len32 & 0xFF);
    buf[1] = (uint8_t)((len32 >> 8) & 0xFF);
    buf[2] = (uint8_t)((len32 >> 16) & 0xFF);
    buf[3] = (uint8_t)((len32 >> 24) & 0xFF);

    pb_ostream_t stream = pb_ostream_from_buffer(buf + 4, encoded_size);
    if (!pb_encode(&stream, gowaku_webview_v1_HelperMessage_fields, msg)) {
        free(buf);
        return -1;
    }
    pthread_mutex_lock(&s->ctrl_out_mu);
    int rc = write_all(s->ctrl_out_fd, buf, 4 + stream.bytes_written);
    pthread_mutex_unlock(&s->ctrl_out_mu);
    free(buf);
    return rc;
}

static void send_fatal(session_t *s, int32_t code, const char *message) {
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_fatal_tag;
    msg.payload.fatal.code = code;
    msg.payload.fatal.message = (char *)message;
    (void)send_helper_msg(s, &msg);
}

static void cef_str_from_utf8(const char *src, cef_string_t *out) {
    memset(out, 0, sizeof(*out));
    if (src && src[0] != '\0') {
        cef_string_utf8_to_utf16(src, strlen(src), out);
    }
}

static char *utf8_from_cef_str(const cef_string_t *src) {
    if (!src || !src->str || src->length == 0) {
        return strdup("");
    }
    cef_string_utf8_t u8 = {0};
    cef_string_utf16_to_utf8(src->str, src->length, &u8);
    char *copy = (char *)malloc(u8.length + 1);
    if (copy) {
        memcpy(copy, u8.str, u8.length);
        copy[u8.length] = '\0';
    }
    cef_string_utf8_clear(&u8);
    return copy;
}

static char *base64_encode(const uint8_t *data, size_t len) {
    static const char tbl[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    size_t out_len = 4 * ((len + 2) / 3);
    char *out = (char *)malloc(out_len + 1);
    if (!out) return NULL;
    size_t j = 0;
    for (size_t i = 0; i < len; ) {
        uint32_t a = i < len ? data[i++] : 0;
        uint32_t b = i < len ? data[i++] : 0;
        uint32_t c = i < len ? data[i++] : 0;
        uint32_t triple = (a << 16) | (b << 8) | c;
        out[j++] = tbl[(triple >> 18) & 0x3F];
        out[j++] = tbl[(triple >> 12) & 0x3F];
        out[j++] = tbl[(triple >> 6) & 0x3F];
        out[j++] = tbl[triple & 0x3F];
    }
    size_t mod = len % 3;
    if (mod == 1) {
        out[out_len - 1] = '=';
        out[out_len - 2] = '=';
    } else if (mod == 2) {
        out[out_len - 1] = '=';
    }
    out[out_len] = '\0';
    return out;
}

/* Ref-counting stubs: handler structs live inside session_t for the session's lifetime. */
static void CEF_CALLBACK ref_add(cef_base_ref_counted_t *b) { (void)b; }
static int CEF_CALLBACK ref_release(cef_base_ref_counted_t *b) { (void)b; return 0; }
static int CEF_CALLBACK ref_has_one(cef_base_ref_counted_t *b) { (void)b; return 0; }
static int CEF_CALLBACK ref_has_at_least_one(cef_base_ref_counted_t *b) { (void)b; return 1; }

static void init_base(cef_base_ref_counted_t *b, size_t sz) {
    memset(b, 0, sz);
    b->size = sz;
    b->add_ref = ref_add;
    b->release = ref_release;
    b->has_one_ref = ref_has_one;
    b->has_at_least_one_ref = ref_has_at_least_one;
}

/* cef_app_t callback: disable Component Updater and Wayland-incompatible Vulkan in OSR. */
static void CEF_CALLBACK app_on_before_cmd_line(
    cef_app_t *self,
    const cef_string_t *process_type,
    cef_command_line_t *cmd_line
) {
    (void)self;
    (void)process_type;
    if (!cmd_line) return;
    cef_string_t sw = {0};
    cef_str_from_utf8("disable-component-update", &sw);
    cmd_line->append_switch(cmd_line, &sw);
    cef_string_clear(&sw);

    cef_string_t k = {0}, v = {0};
    cef_str_from_utf8("disable-features", &k);
    cef_str_from_utf8("Vulkan,DefaultANGLEVulkan,VulkanFromANGLE", &v);
    cmd_line->append_switch_with_value(cmd_line, &k, &v);
    cef_string_clear(&k);
    cef_string_clear(&v);

    if (!getenv("GOWAKU_WEBVIEW_DEBUG")) {
        cef_str_from_utf8("log-level", &k);
        cef_str_from_utf8("3", &v);
        cmd_line->append_switch_with_value(cmd_line, &k, &v);
        cef_string_clear(&k);
        cef_string_clear(&v);
    }
}

/* cef_client_t callbacks */
static cef_render_handler_t *CEF_CALLBACK client_get_render(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->render.base;
}
static cef_display_handler_t *CEF_CALLBACK client_get_display(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->display.base;
}
static cef_load_handler_t *CEF_CALLBACK client_get_load(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->load.base;
}
static cef_life_span_handler_t *CEF_CALLBACK client_get_life(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->life.base;
}
static cef_request_handler_t *CEF_CALLBACK client_get_request(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->req_handler.base;
}
static cef_download_handler_t *CEF_CALLBACK client_get_download(cef_client_t *self) {
    client_wrap_t *w = (client_wrap_t *)self;
    return &w->sess->dl_handler.base;
}

/* Policy URL matching helpers */
static int url_matches_origin_n(const char *url, const char *origin, size_t olen) {
    if (!url || !origin || olen == 0) return 0;
    if (strncmp(url, origin, olen) != 0) return 0;
    char next = url[olen];
    return next == '\0' || next == '/' || next == '?' || next == '#';
}

static int url_is_app_origin(const session_t *s, const char *url) {
    if (!s->app_origin || s->app_origin[0] == '\0') return 0;
    return url_matches_origin_n(url, s->app_origin, strlen(s->app_origin));
}

static int url_allowed(const session_t *s, const char *url) {
    if (!url || url[0] == '\0') return 0;
    if (strcmp(url, "about:blank") == 0) return 1;
    if (strncmp(url, "data:", 5) == 0) return 1;
    if (url_is_app_origin(s, url)) return 1;
    if (strncmp(url, "file://", 7) == 0) return s->allow_local_files ? 1 : 0;
    if (strncmp(url, "http://", 7) == 0 || strncmp(url, "https://", 8) == 0 ||
        strncmp(url, "ws://", 5) == 0 || strncmp(url, "wss://", 6) == 0) {
        if (s->allow_external_net) return 1;
        if (s->allowed_origins) {
            const char *p = s->allowed_origins;
            while (*p) {
                const char *nl = strchr(p, '\n');
                size_t len = nl ? (size_t)(nl - p) : strlen(p);
                while (len > 0 && (p[len - 1] == '\r' || p[len - 1] == ' ' || p[len - 1] == '/')) len--;
                if (len > 0 && url_matches_origin_n(url, p, len)) return 1;
                if (!nl) break;
                p = nl + 1;
            }
        }
        return 0;
    }
    return 0;
}

/* Refcounted async cef_resource_handler_t for scoped app-origin requests */
static void CEF_CALLBACK res_add_ref(cef_base_ref_counted_t *b) {
    res_handler_t *rh = (res_handler_t *)b;
    __atomic_add_fetch(&rh->refcount, 1, __ATOMIC_RELAXED);
}
static int CEF_CALLBACK res_release(cef_base_ref_counted_t *b) {
    res_handler_t *rh = (res_handler_t *)b;
    if (__atomic_sub_fetch(&rh->refcount, 1, __ATOMIC_ACQ_REL) == 0) {
        if (rh->open_cb) rh->open_cb->base.release(&rh->open_cb->base);
        free(rh->mime_type);
        free(rh->body);
        free(rh);
        return 1;
    }
    return 0;
}
static int CEF_CALLBACK res_has_one(cef_base_ref_counted_t *b) {
    res_handler_t *rh = (res_handler_t *)b;
    return __atomic_load_n(&rh->refcount, __ATOMIC_ACQUIRE) == 1;
}
static int CEF_CALLBACK res_has_at_least_one(cef_base_ref_counted_t *b) {
    res_handler_t *rh = (res_handler_t *)b;
    return __atomic_load_n(&rh->refcount, __ATOMIC_ACQUIRE) >= 1;
}

static void res_unlink(session_t *s, res_handler_t *target) {
    res_handler_t **pp = &s->res_head;
    while (*pp) {
        if (*pp == target) {
            *pp = target->next;
            target->next = NULL;
            return;
        }
        pp = &(*pp)->next;
    }
}

static int CEF_CALLBACK res_open(
    cef_resource_handler_t *self,
    cef_request_t *request,
    int *handle_request,
    cef_callback_t *callback
) {
    res_handler_t *rh = (res_handler_t *)self;
    session_t *s = rh->sess;
    cef_string_userfree_t u = request->get_url(request);
    cef_string_userfree_t m = request->get_method(request);
    char *url_u8 = utf8_from_cef_str(u);
    char *method_u8 = utf8_from_cef_str(m);
    if (u) cef_string_userfree_free(u);
    if (m) cef_string_userfree_free(m);

    if (!url_u8 || !url_is_app_origin(s, url_u8)) {
        free(url_u8);
        free(method_u8);
        *handle_request = 1;
        return 0;
    }

    pthread_mutex_lock(&s->res_mu);
    rh->request_id = ++s->next_req_id;
    callback->base.add_ref(&callback->base);
    rh->open_cb = callback;
    res_add_ref(&rh->base.base); /* list owns a ref */
    rh->next = s->res_head;
    s->res_head = rh;
    pthread_mutex_unlock(&s->res_mu);

    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_resource_request_tag;
    msg.payload.resource_request.request_id = rh->request_id;
    msg.payload.resource_request.method = method_u8 ? method_u8 : (char *)"GET";
    msg.payload.resource_request.url = url_u8;
    (void)send_helper_msg(s, &msg);

    free(url_u8);
    free(method_u8);
    *handle_request = 0; /* asynchronous: will call callback->cont when ResourceResponse arrives */
    return 1;
}

static void CEF_CALLBACK res_get_headers(
    cef_resource_handler_t *self,
    cef_response_t *response,
    int64_t *response_length,
    cef_string_t *redirect_url
) {
    (void)redirect_url;
    res_handler_t *rh = (res_handler_t *)self;
    pthread_mutex_lock(&rh->sess->res_mu);
    int status = rh->status_code > 0 ? rh->status_code : 404;
    const char *mime = rh->mime_type ? rh->mime_type : "application/octet-stream";
    size_t blen = rh->body_len;
    pthread_mutex_unlock(&rh->sess->res_mu);

    response->set_status(response, status);
    cef_string_t st = {0};
    cef_str_from_utf8(status == 200 ? "OK" : (status == 404 ? "Not Found" : "Error"), &st);
    response->set_status_text(response, &st);
    cef_string_clear(&st);

    /* CEF set_mime_type expects bare MIME type without "; charset=...". */
    const char *semi = strchr(mime, ';');
    char *bare_mime = semi ? strndup(mime, (size_t)(semi - mime)) : strdup(mime);
    cef_string_t mt = {0};
    cef_str_from_utf8(bare_mime ? bare_mime : "application/octet-stream", &mt);
    response->set_mime_type(response, &mt);
    cef_string_clear(&mt);
    free(bare_mime);

    if (semi) {
        const char *cs = strstr(semi, "charset=");
        if (cs) {
            cs += 8;
            cef_string_t cstr = {0};
            cef_str_from_utf8(cs, &cstr);
            response->set_charset(response, &cstr);
            cef_string_clear(&cstr);
        }
    }
    if (rh->sess->content_sizing && !rh->sess->allow_scripts) {
        cef_string_t hk = {0}, hv = {0};
        cef_str_from_utf8("Content-Security-Policy", &hk);
        cef_str_from_utf8("script-src 'none'", &hv);
        response->set_header_by_name(response, &hk, &hv, 1);
        cef_string_clear(&hk);
        cef_string_clear(&hv);
    }
    *response_length = (int64_t)blen;
}

static int CEF_CALLBACK res_read(
    cef_resource_handler_t *self,
    void *data_out,
    int bytes_to_read,
    int *bytes_read,
    cef_resource_read_callback_t *callback
) {
    (void)callback;
    res_handler_t *rh = (res_handler_t *)self;
    if (rh->read_off >= rh->body_len) {
        *bytes_read = 0;
        return 0;
    }
    size_t rem = rh->body_len - rh->read_off;
    size_t n = rem < (size_t)bytes_to_read ? rem : (size_t)bytes_to_read;
    memcpy(data_out, rh->body + rh->read_off, n);
    rh->read_off += n;
    *bytes_read = (int)n;
    return 1;
}

static void CEF_CALLBACK res_cancel(cef_resource_handler_t *self) {
    res_handler_t *rh = (res_handler_t *)self;
    session_t *s = rh->sess;
    uint64_t req_id = 0;
    int release_list_ref = 0;

    pthread_mutex_lock(&s->res_mu);
    rh->canceled = 1;
    req_id = rh->request_id;
    if (rh->open_cb) {
        rh->open_cb->base.release(&rh->open_cb->base);
        rh->open_cb = NULL;
    }
    res_handler_t *cur = s->res_head;
    while (cur) {
        if (cur == rh) {
            res_unlink(s, rh);
            release_list_ref = 1;
            break;
        }
        cur = cur->next;
    }
    pthread_mutex_unlock(&s->res_mu);

    if (req_id > 0) {
        gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
        msg.which_payload = gowaku_webview_v1_HelperMessage_resource_cancel_tag;
        msg.payload.resource_cancel.request_id = req_id;
        (void)send_helper_msg(s, &msg);
    }
    if (release_list_ref) {
        res_release(&rh->base.base);
    }
}

static res_handler_t *create_res_handler(session_t *s) {
    res_handler_t *rh = (res_handler_t *)calloc(1, sizeof(res_handler_t));
    if (!rh) return NULL;
    rh->refcount = 1;
    rh->sess = s;
    rh->base.base.size = sizeof(rh->base);
    rh->base.base.add_ref = res_add_ref;
    rh->base.base.release = res_release;
    rh->base.base.has_one_ref = res_has_one;
    rh->base.base.has_at_least_one_ref = res_has_at_least_one;
    rh->base.open = res_open;
    rh->base.get_response_headers = res_get_headers;
    rh->base.read = res_read;
    rh->base.cancel = res_cancel;
    return rh;
}

/* cef_resource_request_handler_t callbacks */
static cef_return_value_t CEF_CALLBACK rrh_on_before_resource_load(
    cef_resource_request_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_request_t *request,
    cef_callback_t *callback
) {
    (void)b; (void)frame; (void)callback;
    res_req_wrap_t *w = (res_req_wrap_t *)self;
    cef_string_userfree_t u = request->get_url(request);
    char *url_u8 = utf8_from_cef_str(u);
    if (u) cef_string_userfree_free(u);
    int ok = url_allowed(w->sess, url_u8);
    free(url_u8);
    return ok ? RV_CONTINUE : RV_CANCEL;
}

static cef_resource_handler_t *CEF_CALLBACK rrh_get_resource_handler(
    cef_resource_request_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_request_t *request
) {
    (void)b; (void)frame;
    res_req_wrap_t *w = (res_req_wrap_t *)self;
    cef_string_userfree_t u = request->get_url(request);
    char *url_u8 = utf8_from_cef_str(u);
    if (u) cef_string_userfree_free(u);
    int match = url_is_app_origin(w->sess, url_u8);
    free(url_u8);
    if (!match) return NULL;
    res_handler_t *rh = create_res_handler(w->sess);
    return rh ? &rh->base : NULL;
}

static void CEF_CALLBACK rrh_on_resource_redirect(
    cef_resource_request_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_request_t *request,
    cef_response_t *response,
    cef_string_t *new_url
) {
    (void)b; (void)frame; (void)request; (void)response;
    res_req_wrap_t *w = (res_req_wrap_t *)self;
    char *url_u8 = utf8_from_cef_str(new_url);
    int ok = url_allowed(w->sess, url_u8);
    free(url_u8);
    if (!ok) {
        cef_string_clear(new_url);
        cef_str_from_utf8("about:blank", new_url);
    }
}

/* cef_request_handler_t callbacks */
static int CEF_CALLBACK req_on_before_browse(
    cef_request_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_request_t *request,
    int user_gesture,
    int is_redirect
) {
    (void)b; (void)frame; (void)user_gesture; (void)is_redirect;
    request_wrap_t *w = (request_wrap_t *)self;
    cef_string_userfree_t u = request->get_url(request);
    char *url_u8 = utf8_from_cef_str(u);
    if (u) cef_string_userfree_free(u);
    int ok = url_allowed(w->sess, url_u8);
    free(url_u8);
    return ok ? 0 : 1; /* 1 cancels navigation */
}

static cef_resource_request_handler_t *CEF_CALLBACK req_get_res_req_handler(
    cef_request_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_request_t *request,
    int is_navigation,
    int is_download,
    const cef_string_t *request_initiator,
    int *disable_default_handling
) {
    (void)b; (void)frame; (void)request; (void)is_navigation; (void)is_download; (void)request_initiator; (void)disable_default_handling;
    request_wrap_t *w = (request_wrap_t *)self;
    return &w->sess->res_req_handler.base;
}

/* cef_download_handler_t callback */
static int CEF_CALLBACK dl_on_before_download(
    cef_download_handler_t *self,
    cef_browser_t *b,
    cef_download_item_t *item,
    const cef_string_t *suggested_name,
    cef_before_download_callback_t *callback
) {
    (void)b; (void)item; (void)suggested_name; (void)callback;
    download_wrap_t *w = (download_wrap_t *)self;
    if (!w->sess->allow_downloads) {
        return 0; /* do not call callback->cont -> download canceled */
    }
    return 0;
}

/* cef_life_span_handler_t popup gate */
static int CEF_CALLBACK life_on_before_popup(
    cef_life_span_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    int popup_id,
    const cef_string_t *target_url,
    const cef_string_t *target_frame_name,
    cef_window_open_disposition_t target_disposition,
    int user_gesture,
    const cef_popup_features_t *popup_features,
    cef_window_info_t *window_info,
    cef_client_t **client,
    cef_browser_settings_t *settings,
    cef_dictionary_value_t **extra_info,
    int *no_javascript_access
) {
    (void)b; (void)frame; (void)popup_id; (void)target_frame_name; (void)target_disposition;
    (void)user_gesture; (void)popup_features; (void)window_info; (void)client;
    (void)settings; (void)extra_info; (void)no_javascript_access;
    life_wrap_t *w = (life_wrap_t *)self;
    if (!w->sess->allow_popups) return 1; /* 1 cancels popup */
    char *url_u8 = utf8_from_cef_str(target_url);
    int ok = url_allowed(w->sess, url_u8);
    free(url_u8);
    return ok ? 0 : 1;
}

/* cef_render_handler_t callbacks */
static void CEF_CALLBACK render_get_view_rect(cef_render_handler_t *self, cef_browser_t *b, cef_rect_t *rect) {
    (void)b;
    render_wrap_t *w = (render_wrap_t *)self;
    rect->x = 0;
    rect->y = 0;
    rect->width = (int)w->sess->width;
    rect->height = (int)w->sess->height;
}

static int CEF_CALLBACK render_get_screen_info(cef_render_handler_t *self, cef_browser_t *b, cef_screen_info_t *info) {
    (void)b;
    render_wrap_t *w = (render_wrap_t *)self;
    memset(info, 0, sizeof(*info));
    info->device_scale_factor = w->sess->scale > 0.0f ? w->sess->scale : 1.0f;
    info->depth = 32;
    info->depth_per_component = 8;
    info->rect = (cef_rect_t){0, 0, (int)w->sess->width, (int)w->sess->height};
    info->available_rect = info->rect;
    return 1;
}

static void CEF_CALLBACK render_on_paint(
    cef_render_handler_t *self,
    cef_browser_t *b,
    cef_paint_element_type_t type,
    size_t dirty_count,
    const cef_rect_t *dirty_rects,
    const void *buffer,
    int width,
    int height
) {
    (void)b;
    if (type != PET_VIEW || width <= 0 || height <= 0) return;

    render_wrap_t *w = (render_wrap_t *)self;
    session_t *s = w->sess;
    if (s->closing || s->closed) return;

    uint32_t scale_bits = 0;
    float sc = s->scale > 0.0f ? s->scale : 1.0f;
    memcpy(&scale_bits, &sc, sizeof(scale_bits));

    size_t frame_bytes = (size_t)width * (size_t)height * 4u;
    int need_full = (s->last_painted_size_gen != s->size_gen) || (dirty_count == 0) || (dirty_rects == NULL);
    cef_rect_t full_rect = {0, 0, width, height};
    const cef_rect_t *rects = need_full ? &full_rect : dirty_rects;
    size_t rcount = need_full ? 1 : dirty_count;
    s->last_painted_size_gen = s->size_gen;
    if (s->pointer_hold) {
        float ew = (float)s->width * sc, eh = (float)s->height * sc;
        if ((float)width > ew - 1.0f && (float)width < ew + 1.0f &&
            (float)height > eh - 1.0f && (float)height < eh + 1.0f) {
            s->pointer_hold = 0;
        }
    }

    /* Mode 2: POSIX Shared Memory + dirty rects (zero pixel bytes over pipe). */
    if (s->transport_mode == TRANSPORT_SHM_DIRTY && s->shm_ptr != NULL && frame_bytes <= s->shm_slot_size) {
        uint32_t slot = s->shm_slot_idx & 1u;
        s->shm_slot_idx++;
        uint32_t slot_offset = (uint32_t)(slot * s->shm_slot_size);
        uint8_t *dst_base = s->shm_ptr + slot_offset;
        const uint8_t *src_base = (const uint8_t *)buffer;
        size_t stride = (size_t)width * 4u;
        for (size_t i = 0; i < rcount; i++) {
            int rx = rects[i].x, ry = rects[i].y, rw = rects[i].width, rh = rects[i].height;
            if (rx < 0) { rw += rx; rx = 0; }
            if (ry < 0) { rh += ry; ry = 0; }
            if (rx + rw > width) rw = width - rx;
            if (ry + rh > height) rh = height - ry;
            if (rw <= 0 || rh <= 0) continue;
            size_t row_bytes = (size_t)rw * 4u;
            for (int row = 0; row < rh; row++) {
                size_t off = (size_t)(ry + row) * stride + (size_t)rx * 4u;
                memcpy(dst_base + off, src_base + off, row_bytes);
            }
        }
        uint32_t hdr[9] = {
            FRAME_MAGIC, s->size_gen, s->nav_gen,
            (uint32_t)width, (uint32_t)height, scale_bits,
            PIXEL_FORMAT_SHM_DIRTY, slot_offset, (uint32_t)rcount,
        };
        if (write_all(s->frame_out_fd, hdr, sizeof(hdr)) != 0) {
            s->closing = 1;
            return;
        }
        for (size_t i = 0; i < rcount; i++) {
            uint32_t r[4] = {
                (uint32_t)(rects[i].x < 0 ? 0 : rects[i].x),
                (uint32_t)(rects[i].y < 0 ? 0 : rects[i].y),
                (uint32_t)(rects[i].width < 0 ? 0 : rects[i].width),
                (uint32_t)(rects[i].height < 0 ? 0 : rects[i].height),
            };
            if (r[0] + r[2] > (uint32_t)width) r[2] = (uint32_t)width - r[0];
            if (r[1] + r[3] > (uint32_t)height) r[3] = (uint32_t)height - r[1];
            if (write_all(s->frame_out_fd, r, sizeof(r)) != 0) {
                s->closing = 1;
                return;
            }
        }
        return;
    }

    /* Mode 1: Dirty rectangles over pipe (only changed pixels). */
    if (s->transport_mode == TRANSPORT_PIPE_DIRTY) {
        uint32_t hdr[8] = {
            FRAME_MAGIC, s->size_gen, s->nav_gen,
            (uint32_t)width, (uint32_t)height, scale_bits,
            PIXEL_FORMAT_DIRTY_BGRA8888, (uint32_t)rcount,
        };
        if (write_all(s->frame_out_fd, hdr, sizeof(hdr)) != 0) {
            s->closing = 1;
            return;
        }
        const uint8_t *src_base = (const uint8_t *)buffer;
        size_t stride = (size_t)width * 4u;
        for (size_t i = 0; i < rcount; i++) {
            int rx = rects[i].x < 0 ? 0 : rects[i].x;
            int ry = rects[i].y < 0 ? 0 : rects[i].y;
            int rw = rects[i].width;
            int rh = rects[i].height;
            if (rx + rw > width) rw = width - rx;
            if (ry + rh > height) rh = height - ry;
            if (rw < 0) rw = 0;
            if (rh < 0) rh = 0;
            uint32_t r[4] = {(uint32_t)rx, (uint32_t)ry, (uint32_t)rw, (uint32_t)rh};
            if (write_all(s->frame_out_fd, r, sizeof(r)) != 0) {
                s->closing = 1;
                return;
            }
            size_t row_bytes = (size_t)rw * 4u;
            for (int row = 0; row < rh; row++) {
                size_t off = (size_t)(ry + row) * stride + (size_t)rx * 4u;
                if (write_all(s->frame_out_fd, src_base + off, row_bytes) != 0) {
                    s->closing = 1;
                    return;
                }
            }
        }
        return;
    }

    /* Mode 0 (default): Full BGRA frame over pipe. */
    uint32_t hdr[7] = {
        FRAME_MAGIC,
        s->size_gen,
        s->nav_gen,
        (uint32_t)width,
        (uint32_t)height,
        scale_bits,
        PIXEL_FORMAT_BGRA8888,
    };
    if (write_all(s->frame_out_fd, hdr, sizeof(hdr)) != 0 ||
        write_all(s->frame_out_fd, buffer, frame_bytes) != 0) {
        s->closing = 1;
    }
}

static int CEF_CALLBACK display_on_cursor_change(
    cef_display_handler_t *self,
    cef_browser_t *b,
    cef_cursor_handle_t cursor,
    cef_cursor_type_t type,
    const cef_cursor_info_t *custom_cursor_info
) {
    (void)b;
    (void)cursor;
    (void)custom_cursor_info;
    display_wrap_t *w = (display_wrap_t *)self;
    if (!w->sess->ready || w->sess->closing) return 0;
    gowaku_webview_v1_CursorType ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_POINTER;
    switch (type) {
    case CT_HAND: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_HAND; break;
    case CT_IBEAM: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_IBEAM; break;
    case CT_CROSS: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_CROSS; break;
    case CT_MOVE: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_MOVE; break;
    case CT_EASTWESTRESIZE: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_EW_RESIZE; break;
    case CT_NORTHSOUTHRESIZE: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_NS_RESIZE; break;
    case CT_NOTALLOWED: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_NOT_ALLOWED; break;
    case CT_WAIT: ct = gowaku_webview_v1_CursorType_CURSOR_TYPE_WAIT; break;
    default: break;
    }
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_cursor_tag;
    msg.payload.cursor.cursor = ct;
    (void)send_helper_msg(w->sess, &msg);
    return 0;
}

/* cef_display_handler_t callbacks */
static void CEF_CALLBACK display_on_title(cef_display_handler_t *self, cef_browser_t *b, const cef_string_t *title) {
    (void)b;
    display_wrap_t *w = (display_wrap_t *)self;
    if (!w->sess->ready || w->sess->closing) return;
    char *u8 = utf8_from_cef_str(title);
    if (!u8) return;
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_title_tag;
    msg.payload.title.title = u8;
    (void)send_helper_msg(w->sess, &msg);
    free(u8);
}

static int CEF_CALLBACK display_on_console_message(
    cef_display_handler_t *self,
    cef_browser_t *b,
    cef_log_severity_t level,
    const cef_string_t *message,
    const cef_string_t *source,
    int line
) {
    (void)b;
    (void)level;
    (void)source;
    (void)line;
    display_wrap_t *w = (display_wrap_t *)self;
    session_t *s = w->sess;
    if (!s->ready || s->closing || !message) {
        return 0;
    }
    if (!s->content_sizing && !s->allow_messaging) {
        return 0;
    }
    char *u8 = utf8_from_cef_str(message);
    if (!u8) return 0;
    if (s->content_sizing && s->sizing_prefix[0]) {
        size_t plen = strlen(s->sizing_prefix);
        if (strncmp(u8, s->sizing_prefix, plen) == 0) {
            unsigned int ch = 0, sh = 0, clh = 0, st = 0, vw = 0;
            if (sscanf(u8 + plen, "%u:%u:%u:%u:%u", &ch, &sh, &clh, &st, &vw) == 5) {
                gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
                msg.which_payload = gowaku_webview_v1_HelperMessage_content_size_tag;
                msg.payload.content_size.content_height = ch;
                msg.payload.content_size.scroll_height = sh;
                msg.payload.content_size.client_height = clh;
                msg.payload.content_size.scroll_top = st;
                msg.payload.content_size.width = vw;
                (void)send_helper_msg(s, &msg);
            }
            free(u8);
            return 1; /* suppress internal channel message from console/stderr */
        }
    }
    if (s->allow_messaging && s->msg_prefix[0]) {
        size_t mplen = strlen(s->msg_prefix);
        if (strncmp(u8, s->msg_prefix, mplen) == 0) {
            if (s->messaging_origin && s->current_origin &&
                strcmp(s->current_origin, s->messaging_origin) == 0) {
                const char *rest = u8 + mplen;
                const char *sep = strchr(rest, ':');
                if (sep && sep > rest) {
                    size_t ch_len = (size_t)(sep - rest);
                    const char *payload = sep + 1;
                    size_t pay_len = strlen(payload);
                    if (pay_len <= s->max_message_bytes && ch_len < 256) {
                        char *ch_str = strndup(rest, ch_len);
                        pb_bytes_array_t *pbytes = (pb_bytes_array_t *)malloc(PB_BYTES_ARRAY_T_ALLOCSIZE(pay_len));
                        if (ch_str && pbytes) {
                            pbytes->size = (pb_size_t)pay_len;
                            if (pay_len > 0) memcpy(pbytes->bytes, payload, pay_len);
                            gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
                            msg.which_payload = gowaku_webview_v1_HelperMessage_app_message_tag;
                            msg.payload.app_message.nav_gen = s->doc_gen;
                            msg.payload.app_message.origin = s->current_origin;
                            msg.payload.app_message.channel = ch_str;
                            msg.payload.app_message.payload = pbytes;
                            (void)send_helper_msg(s, &msg);
                        }
                        free(ch_str);
                        free(pbytes);
                    }
                }
            }
            free(u8);
            return 1; /* suppress app bridge message from console/stderr */
        }
    }
    free(u8);
    return 0;
}

static char *extract_origin_alloc(const char *url) {
    if (!url) return strdup("");
    const char *p = NULL;
    if (strncmp(url, "https://", 8) == 0) p = url + 8;
    else if (strncmp(url, "http://", 7) == 0) p = url + 7;
    else return strdup("");
    const char *slash = strchr(p, '/');
    size_t len = slash ? (size_t)(slash - url) : strlen(url);
    return strndup(url, len);
}

static void inject_messaging_bridge(session_t *s, cef_frame_t *frame) {
    if (!s->allow_messaging || !frame || !s->msg_prefix[0] || !s->msg_token[0]) return;
    static const char *tmpl =
        "(function(){"
        "if(window.gowaku)return;"
        "const emit=console.debug.bind(console);"
        "const pfx='%s';"
        "const maxBytes=%u;"
        "const listeners=Object.create(null);"
        "function dispatch(ch,payload){"
        "const arr=listeners[ch];if(!arr)return;"
        "for(let i=0;i<arr.length;i++){try{arr[i](payload);}catch(e){}}"
        "}"
        "Object.defineProperty(window,'__gwvDispatch_%s',{value:dispatch,enumerable:false,configurable:false,writable:false});"
        "const api=Object.freeze({"
        "postMessage:function(channel,data){"
        "if(typeof channel!=='string'||!channel||channel.indexOf(':')>=0){throw new Error('invalid channel');}"
        "const json=JSON.stringify(data===undefined?null:data);"
        /* The helper counts the payload in UTF-8 bytes, so the page counts it the same way. */
        "if(new TextEncoder().encode(json).length>maxBytes){throw new Error('message exceeds max size');}"
        "emit(pfx+channel+':'+json);"
        "},"
        "onMessage:function(channel,fn){"
        "if(typeof channel!=='string'||typeof fn!=='function')return function(){};"
        "if(!listeners[channel])listeners[channel]=[];"
        "listeners[channel].push(fn);"
        "return function(){const a=listeners[channel];if(!a)return;const i=a.indexOf(fn);if(i>=0)a.splice(i,1);};"
        "}"
        "});"
        "Object.defineProperty(window,'gowaku',{value:api,enumerable:true,configurable:false,writable:false});"
        "window.dispatchEvent(new Event('gowaku:ready'));"
        "})();";
    char js[2048];
    int n = snprintf(js, sizeof(js), tmpl, s->msg_prefix, (unsigned int)s->max_message_bytes, s->msg_token);
    if (n <= 0 || (size_t)n >= sizeof(js)) return;
    cef_string_t code = {0}, script_url = {0};
    cef_str_from_utf8(js, &code);
    cef_str_from_utf8("gwv://internal/messaging", &script_url);
    frame->execute_java_script(frame, &code, &script_url, 0);
    cef_string_clear(&code);
    cef_string_clear(&script_url);
}

static void inject_sizing_observer(session_t *s, cef_frame_t *frame) {
    if (!s->content_sizing || !frame || !s->sizing_prefix[0]) return;
    static const char *tmpl =
        "(function(){"
        "if(!document.documentElement||document.documentElement.dataset.gwvSz==='1')return;"
        "document.documentElement.dataset.gwvSz='1';"
        "const emit=console.debug.bind(console);"
        "const pfx='%s';"
        "let last='',raf=0;"
        "function measure(){"
        "raf=0;"
        "const b=document.body,d=document.documentElement;"
        "if(!b||!d)return;"
        "const cs=getComputedStyle(b);"
        "const mt=parseFloat(cs.marginTop)||0,mb=parseFloat(cs.marginBottom)||0;"
        "let ch=Math.ceil(b.getBoundingClientRect().height+mt+mb);"
        "try{const r=document.createRange();r.selectNodeContents(b);"
        "const rr=r.getBoundingClientRect();"
        "if(rr.height>0){const rh=Math.ceil(rr.height+mt+mb);if(rh>ch)ch=rh;}}catch(e){}"
        /* The root holds the body's margins as they collapse with its children's: a first
         * paragraph's top margin wider than the body's lies outside the body's box. */
        "const ds=getComputedStyle(d);"
        "const dh=Math.ceil(d.getBoundingClientRect().height+(parseFloat(ds.marginTop)||0)+(parseFloat(ds.marginBottom)||0));"
        "if(dh>ch)ch=dh;"
        "if(ch<1)ch=1;"
        "const sh=Math.ceil(Math.max(d.scrollHeight,b.scrollHeight,ch));"
        "const clh=Math.ceil(d.clientHeight||window.innerHeight||0);"
        "const st=Math.max(0,Math.round(window.scrollY||d.scrollTop||b.scrollTop||0));"
        "const vw=Math.ceil(window.innerWidth||d.clientWidth||0);"
        "const m=ch+':'+sh+':'+clh+':'+st+':'+vw;"
        "if(m!==last){last=m;emit(pfx+m);}"
        "}"
        "function sched(){if(!raf)raf=requestAnimationFrame(measure);}"
        "if(typeof ResizeObserver!=='undefined'&&document.body){new ResizeObserver(sched).observe(document.body);}"
        "if(typeof MutationObserver!=='undefined'&&document.body){"
        "new MutationObserver(sched).observe(document.body,{childList:true,subtree:true,attributes:true,characterData:true});}"
        "window.addEventListener('resize',sched,{passive:true});"
        "window.addEventListener('scroll',sched,{passive:true});"
        "window.addEventListener('load',sched,true);"
        "if(document.fonts){"
        "if(document.fonts.ready)document.fonts.ready.then(sched);"
        "if(document.fonts.addEventListener)document.fonts.addEventListener('loadingdone',sched);}"
        "measure();"
        "})();";
    char js[4096];
    int n = snprintf(js, sizeof(js), tmpl, s->sizing_prefix);
    if (n <= 0 || (size_t)n >= sizeof(js)) return;
    cef_string_t code = {0}, script_url = {0};
    cef_str_from_utf8(js, &code);
    cef_str_from_utf8("gwv://internal/sizing", &script_url);
    frame->execute_java_script(frame, &code, &script_url, 0);
    cef_string_clear(&code);
    cef_string_clear(&script_url);
}

/* cef_load_handler_t callbacks */
static void CEF_CALLBACK load_on_state_change(
    cef_load_handler_t *self,
    cef_browser_t *b,
    int is_loading,
    int can_go_back,
    int can_go_forward
) {
    (void)b;
    load_wrap_t *w = (load_wrap_t *)self;
    if (!w->sess->ready || w->sess->closing) return;
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_loading_tag;
    msg.payload.loading.loading = is_loading != 0;
    msg.payload.loading.can_go_back = can_go_back != 0;
    msg.payload.loading.can_go_forward = can_go_forward != 0;
    (void)send_helper_msg(w->sess, &msg);
}

static void CEF_CALLBACK load_on_end(
    cef_load_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    int http_status_code
) {
    (void)b;
    (void)http_status_code;
    if (!frame || !frame->is_main(frame)) return;
    load_wrap_t *w = (load_wrap_t *)self;
    if (!w->sess->ready || w->sess->closing) return;
    cef_string_userfree_t url_str = frame->get_url(frame);
    char *u8 = utf8_from_cef_str(url_str);
    if (url_str) cef_string_userfree_free(url_str);
    if (!u8) return;
    int is_blank = (strcmp(u8, "about:blank") == 0);
    if (!is_blank) {
        w->sess->doc_gen++;
        free(w->sess->current_origin);
        w->sess->current_origin = extract_origin_alloc(u8);
    }
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_navigated_tag;
    msg.payload.navigated.nav_gen = is_blank ? w->sess->nav_gen : w->sess->doc_gen;
    msg.payload.navigated.url = u8;
    (void)send_helper_msg(w->sess, &msg);
    if (!is_blank) {
        if (w->sess->content_sizing) {
            inject_sizing_observer(w->sess, frame);
        }
        if (w->sess->allow_messaging && w->sess->messaging_origin && w->sess->current_origin &&
            strcmp(w->sess->current_origin, w->sess->messaging_origin) == 0) {
            inject_messaging_bridge(w->sess, frame);
        }
    }
    free(u8);
}

static void CEF_CALLBACK load_on_error(
    cef_load_handler_t *self,
    cef_browser_t *b,
    cef_frame_t *frame,
    cef_errorcode_t error_code,
    const cef_string_t *error_text,
    const cef_string_t *failed_url
) {
    (void)b;
    if (!frame || !frame->is_main(frame)) return;
    if (error_code == ERR_ABORTED) return;
    load_wrap_t *w = (load_wrap_t *)self;
    char *err_u8 = utf8_from_cef_str(error_text);
    char *url_u8 = utf8_from_cef_str(failed_url);
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_load_error_tag;
    msg.payload.load_error.nav_gen = w->sess->nav_gen;
    msg.payload.load_error.error_code = (int32_t)error_code;
    msg.payload.load_error.error_text = err_u8 ? err_u8 : (char *)"";
    msg.payload.load_error.failed_url = url_u8 ? url_u8 : (char *)"";
    (void)send_helper_msg(w->sess, &msg);
    free(err_u8);
    free(url_u8);
}

/* cef_life_span_handler_t callbacks */
static void CEF_CALLBACK life_on_before_close(cef_life_span_handler_t *self, cef_browser_t *b) {
    (void)b;
    life_wrap_t *w = (life_wrap_t *)self;
    w->sess->closed = 1;
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_closed_tag;
    (void)send_helper_msg(w->sess, &msg);
}

static void send_utf8_text(cef_browser_host_t *h, const char *text) {
    if (!text) return;
    const uint8_t *p = (const uint8_t *)text;
    while (*p) {
        uint32_t cp = 0;
        if ((*p & 0x80) == 0) {
            cp = *p++;
        } else if ((*p & 0xE0) == 0xC0 && (p[1] & 0xC0) == 0x80) {
            cp = ((uint32_t)(p[0] & 0x1F) << 6) | (uint32_t)(p[1] & 0x3F);
            p += 2;
        } else if ((*p & 0xF0) == 0xE0 && (p[1] & 0xC0) == 0x80 && (p[2] & 0xC0) == 0x80) {
            cp = ((uint32_t)(p[0] & 0x0F) << 12) | ((uint32_t)(p[1] & 0x3F) << 6) | (uint32_t)(p[2] & 0x3F);
            p += 3;
        } else if ((*p & 0xF8) == 0xF0 && (p[1] & 0xC0) == 0x80 && (p[2] & 0xC0) == 0x80 && (p[3] & 0xC0) == 0x80) {
            cp = ((uint32_t)(p[0] & 0x07) << 18) | ((uint32_t)(p[1] & 0x3F) << 12) | ((uint32_t)(p[2] & 0x3F) << 6) | (uint32_t)(p[3] & 0x3F);
            p += 4;
        } else {
            p++;
            continue;
        }
        if (cp <= 0xFFFF) {
            cef_key_event_t k = {.size = sizeof(k), .type = KEYEVENT_CHAR, .windows_key_code = (int)cp, .character = (char16_t)cp, .unmodified_character = (char16_t)cp};
            h->send_key_event(h, &k);
        } else {
            cp -= 0x10000;
            uint16_t hi = (uint16_t)(0xD800 | (cp >> 10));
            uint16_t lo = (uint16_t)(0xDC00 | (cp & 0x3FF));
            cef_key_event_t k1 = {.size = sizeof(k1), .type = KEYEVENT_CHAR, .windows_key_code = hi, .character = hi, .unmodified_character = hi};
            cef_key_event_t k2 = {.size = sizeof(k2), .type = KEYEVENT_CHAR, .windows_key_code = lo, .character = lo, .unmodified_character = lo};
            h->send_key_event(h, &k1);
            h->send_key_event(h, &k2);
        }
    }
}

static void handle_host_message(session_t *s, const gowaku_webview_v1_HostMessage *msg) {
    cef_browser_host_t *h = s->host;
    cef_browser_t *b = s->browser;
    switch (msg->which_payload) {
    case gowaku_webview_v1_HostMessage_load_url_tag: {
        s->nav_gen = msg->payload.load_url.nav_gen;
        const char *url = msg->payload.load_url.url ? msg->payload.load_url.url : "about:blank";
        cef_frame_t *f = b->get_main_frame(b);
        if (f) {
            cef_string_t u = {0};
            cef_str_from_utf8(url, &u);
            f->load_url(f, &u);
            cef_string_clear(&u);
            f->base.release(&f->base);
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_load_html_tag: {
        s->nav_gen = msg->payload.load_html.nav_gen;
        const char *html = msg->payload.load_html.html ? msg->payload.load_html.html : "";
        char *b64 = base64_encode((const uint8_t *)html, strlen(html));
        if (b64) {
            const char *prefix = "data:text/html;charset=utf-8;base64,";
            size_t total = strlen(prefix) + strlen(b64) + 1;
            char *data_url = (char *)malloc(total);
            if (data_url) {
                snprintf(data_url, total, "%s%s", prefix, b64);
                cef_frame_t *f = b->get_main_frame(b);
                if (f) {
                    cef_string_t u = {0};
                    cef_str_from_utf8(data_url, &u);
                    f->load_url(f, &u);
                    cef_string_clear(&u);
                    f->base.release(&f->base);
                }
                free(data_url);
            }
            free(b64);
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_navigate_tag:
        switch (msg->payload.navigate.action) {
        case gowaku_webview_v1_NavigateAction_NAVIGATE_ACTION_BACK:
            b->go_back(b);
            break;
        case gowaku_webview_v1_NavigateAction_NAVIGATE_ACTION_FORWARD:
            b->go_forward(b);
            break;
        case gowaku_webview_v1_NavigateAction_NAVIGATE_ACTION_RELOAD:
            b->reload(b);
            break;
        case gowaku_webview_v1_NavigateAction_NAVIGATE_ACTION_STOP:
            b->stop_load(b);
            break;
        default:
            break;
        }
        break;
    case gowaku_webview_v1_HostMessage_resize_tag:
        if (msg->payload.resize.width > 0 && msg->payload.resize.height > 0) {
            float sc = msg->payload.resize.scale > 0.0f ? msg->payload.resize.scale : 1.0f;
            int changed = s->width != msg->payload.resize.width ||
                          s->height != msg->payload.resize.height || s->scale != sc;
            s->size_gen = msg->payload.resize.size_gen;
            s->width = msg->payload.resize.width;
            s->height = msg->payload.resize.height;
            s->scale = sc;
            h->notify_screen_info_changed(h);
            h->was_resized(h);
            if (changed && !s->hidden) {
                s->pointer_hold = 1;
                s->pointer_hold_until_ms = mono_ms() + POINTER_HOLD_MAX_MS;
            }
        }
        break;
    case gowaku_webview_v1_HostMessage_mouse_tag: {
        const gowaku_webview_v1_MouseEvent *me = &msg->payload.mouse;
        cef_mouse_event_t cm = {.x = me->x, .y = me->y, .modifiers = me->modifiers};
        cef_mouse_button_type_t btn = MBT_LEFT;
        if (me->button == gowaku_webview_v1_MouseButton_MOUSE_BUTTON_MIDDLE) btn = MBT_MIDDLE;
        else if (me->button == gowaku_webview_v1_MouseButton_MOUSE_BUTTON_RIGHT) btn = MBT_RIGHT;
        int clicks = me->click_count > 0 ? me->click_count : 1;
        switch (me->kind) {
        case gowaku_webview_v1_MouseKind_MOUSE_KIND_MOVE:
            h->send_mouse_move_event(h, &cm, 0);
            break;
        case gowaku_webview_v1_MouseKind_MOUSE_KIND_LEAVE:
            h->send_mouse_move_event(h, &cm, 1);
            break;
        case gowaku_webview_v1_MouseKind_MOUSE_KIND_DOWN:
            h->send_mouse_move_event(h, &cm, 0);
            cm.modifiers |= (btn == MBT_LEFT ? EVENTFLAG_LEFT_MOUSE_BUTTON :
                             btn == MBT_RIGHT ? EVENTFLAG_RIGHT_MOUSE_BUTTON : EVENTFLAG_MIDDLE_MOUSE_BUTTON);
            h->send_mouse_click_event(h, &cm, btn, 0, clicks);
            break;
        case gowaku_webview_v1_MouseKind_MOUSE_KIND_UP:
            h->send_mouse_click_event(h, &cm, btn, 1, clicks);
            break;
        default:
            break;
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_wheel_tag: {
        const gowaku_webview_v1_WheelEvent *we = &msg->payload.wheel;
        cef_mouse_event_t cm = {.x = we->x, .y = we->y, .modifiers = we->modifiers};
        h->send_mouse_wheel_event(h, &cm, we->delta_x, we->delta_y);
        break;
    }
    case gowaku_webview_v1_HostMessage_text_tag:
        send_utf8_text(h, msg->payload.text.text);
        break;
    case gowaku_webview_v1_HostMessage_key_tag: {
        const gowaku_webview_v1_KeyEvent *ke = &msg->payload.key;
        cef_key_event_t ck = {.size = sizeof(ck), .windows_key_code = ke->key_code, .modifiers = ke->modifiers};
        if (ke->kind == gowaku_webview_v1_KeyKind_KEY_KIND_DOWN) {
            ck.type = KEYEVENT_RAWKEYDOWN;
            h->send_key_event(h, &ck);
        } else if (ke->kind == gowaku_webview_v1_KeyKind_KEY_KIND_UP) {
            ck.type = KEYEVENT_KEYUP;
            h->send_key_event(h, &ck);
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_focus_tag:
        h->set_focus(h, msg->payload.focus.focused ? 1 : 0);
        break;
    case gowaku_webview_v1_HostMessage_close_tag:
        if (!s->closing) {
            s->closing = 1;
            h->close_browser(h, 1);
        }
        break;
    case gowaku_webview_v1_HostMessage_set_hidden_tag:
        s->hidden = msg->payload.set_hidden.hidden ? 1 : 0;
        if (s->hidden) s->pointer_hold = 0; /* a hidden view paints nothing */
        h->was_hidden(h, s->hidden);
        break;
    case gowaku_webview_v1_HostMessage_clipboard_tag: {
        cef_frame_t *f = b->get_focused_frame(b);
        if (!f) f = b->get_main_frame(b);
        if (f) {
            switch (msg->payload.clipboard.action) {
            case gowaku_webview_v1_ClipboardAction_CLIPBOARD_ACTION_COPY: f->copy(f); break;
            case gowaku_webview_v1_ClipboardAction_CLIPBOARD_ACTION_CUT: f->cut(f); break;
            case gowaku_webview_v1_ClipboardAction_CLIPBOARD_ACTION_PASTE: f->paste(f); break;
            case gowaku_webview_v1_ClipboardAction_CLIPBOARD_ACTION_SELECT_ALL: f->select_all(f); break;
            default: break;
            }
            f->base.release(&f->base);
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_ime_tag: {
        const gowaku_webview_v1_IMEEvent *ie = &msg->payload.ime;
        cef_range_t replace_range = {(uint32_t)-1, (uint32_t)-1};
        switch (ie->kind) {
        case gowaku_webview_v1_IMEKind_IME_KIND_SET_COMPOSITION: {
            cef_string_t txt = {0};
            cef_str_from_utf8(ie->text ? ie->text : "", &txt);
            cef_range_t sel = {(uint32_t)txt.length, (uint32_t)txt.length};
            h->ime_set_composition(h, &txt, 0, NULL, &replace_range, &sel);
            cef_string_clear(&txt);
            break;
        }
        case gowaku_webview_v1_IMEKind_IME_KIND_COMMIT: {
            cef_string_t txt = {0};
            cef_str_from_utf8(ie->text ? ie->text : "", &txt);
            h->ime_commit_text(h, &txt, &replace_range, 0);
            cef_string_clear(&txt);
            break;
        }
        case gowaku_webview_v1_IMEKind_IME_KIND_CANCEL:
            h->ime_cancel_composition(h);
            break;
        default:
            break;
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_resource_response_tag: {
        const gowaku_webview_v1_ResourceResponse *rr = &msg->payload.resource_response;
        res_handler_t *found = NULL;
        cef_callback_t *cb = NULL;
        pthread_mutex_lock(&s->res_mu);
        res_handler_t *cur = s->res_head;
        while (cur) {
            if (cur->request_id == rr->request_id) {
                found = cur;
                res_unlink(s, cur);
                break;
            }
            cur = cur->next;
        }
        if (found && !found->canceled) {
            found->status_code = rr->status_code > 0 ? rr->status_code : 200;
            found->mime_type = strdup(rr->mime_type ? rr->mime_type : "application/octet-stream");
            if (rr->body && rr->body->size > 0) {
                found->body = (uint8_t *)malloc(rr->body->size);
                if (found->body) {
                    memcpy(found->body, rr->body->bytes, rr->body->size);
                    found->body_len = rr->body->size;
                }
            }
            found->ready = 1;
            cb = found->open_cb;
            found->open_cb = NULL;
        }
        pthread_mutex_unlock(&s->res_mu);
        if (cb) {
            cb->cont(cb);
            cb->base.release(&cb->base);
        }
        if (found) {
            res_release(&found->base.base); /* release list's ref */
        }
        break;
    }
    case gowaku_webview_v1_HostMessage_app_message_tag: {
        const gowaku_webview_v1_HostAppMessage *am = &msg->payload.app_message;
        if (!s->allow_messaging || !s->browser || !s->current_origin || !s->messaging_origin) break;
        if (strcmp(s->current_origin, s->messaging_origin) != 0) break;
        if (am->origin && am->origin[0] != '\0' && strcmp(am->origin, s->current_origin) != 0) break;
        if (am->nav_gen != 0 && am->nav_gen != s->doc_gen) break;
        if (!am->channel || !am->channel[0]) break;
        size_t pay_len = am->payload ? (size_t)am->payload->size : 0;
        if (pay_len > s->max_message_bytes) break;
        char *ch_b64 = base64_encode((const uint8_t *)am->channel, strlen(am->channel));
        char *pay_b64 = pay_len > 0
            ? base64_encode(am->payload->bytes, pay_len)
            : base64_encode((const uint8_t *)"null", 4);
        if (ch_b64 && pay_b64) {
            size_t js_cap = strlen(ch_b64) + strlen(pay_b64) + 256;
            char *js = (char *)malloc(js_cap);
            if (js) {
                snprintf(js, js_cap,
                    "(function(){const fn=window['__gwvDispatch_%s'];if(!fn)return;"
                    "const d=new TextDecoder();"
                    "const b=Uint8Array.from(atob('%s'),c=>c.charCodeAt(0));"
                    "fn(atob('%s'),JSON.parse(d.decode(b)));})();",
                    s->msg_token, pay_b64, ch_b64);
                cef_frame_t *frame = s->browser->get_main_frame(s->browser);
                if (frame) {
                    cef_string_t code = {0}, script_url = {0};
                    cef_str_from_utf8(js, &code);
                    cef_str_from_utf8("gwv://internal/messaging-dispatch", &script_url);
                    frame->execute_java_script(frame, &code, &script_url, 0);
                    cef_string_clear(&code);
                    cef_string_clear(&script_url);
                    frame->base.release(&frame->base);
                }
                free(js);
            }
        }
        free(ch_b64);
        free(pay_b64);
        break;
    }
    default:
        break;
    }
}

typedef struct {
    uint8_t *buf;
    size_t cap;
    size_t len;
} read_buf_t;

static int read_buf_ensure(read_buf_t *rb, size_t extra) {
    if (rb->len + extra <= rb->cap) return 0;
    size_t next = rb->cap ? rb->cap * 2 : 65536;
    while (next < rb->len + extra) next *= 2;
    uint8_t *p = (uint8_t *)realloc(rb->buf, next);
    if (!p) return -1;
    rb->buf = p;
    rb->cap = next;
    return 0;
}

int main(int argc, char **argv) {
    cef_main_args_t args = {argc, argv};
    cef_api_hash(CEF_API_VERSION, 0);
    int sub = cef_execute_process(&args, NULL, NULL);
    if (sub >= 0) return sub;

    /* Separate control stdout from CEF/Chromium stdout noise. */
    int ctrl_out_fd = dup(1);
    if (ctrl_out_fd < 0) return 1;
    fcntl(ctrl_out_fd, F_SETFD, FD_CLOEXEC);
    dup2(2, 1);

    int frame_out_fd = 3;
    fcntl(frame_out_fd, F_SETFD, FD_CLOEXEC);

    session_t *s = (session_t *)calloc(1, sizeof(session_t));
    if (!s) return 1;
    pthread_mutex_init(&s->ctrl_out_mu, NULL);
    pthread_mutex_init(&s->res_mu, NULL);
    s->ctrl_in_fd = 0;
    s->ctrl_out_fd = ctrl_out_fd;
    s->frame_out_fd = frame_out_fd;
    s->width = 640;
    s->height = 480;
    s->scale = 1.0f;
    s->size_gen = 1;

    /* 1. Send Hello with protocol version and CEF version. */
    {
        gowaku_webview_v1_HelperMessage hello = gowaku_webview_v1_HelperMessage_init_zero;
        hello.which_payload = gowaku_webview_v1_HelperMessage_hello_tag;
        hello.payload.hello.protocol_version = PROTOCOL_VERSION;
        hello.payload.hello.cef_version = (char *)CEF_VERSION;
        if (send_helper_msg(s, &hello) != 0) {
            free(s);
            return 2;
        }
    }

    /* 2. Read Init synchronously before initializing CEF. */
    uint8_t hdr4[4];
    if (read_all_blocking(s->ctrl_in_fd, hdr4, 4) != 0) {
        free(s);
        return 3;
    }
    uint32_t init_len = (uint32_t)hdr4[0] | ((uint32_t)hdr4[1] << 8) | ((uint32_t)hdr4[2] << 16) | ((uint32_t)hdr4[3] << 24);
    if (init_len > MAX_CONTROL_BYTES) {
        free(s);
        return 3;
    }
    uint8_t *init_raw = (uint8_t *)malloc(init_len > 0 ? init_len : 1);
    if (!init_raw || (init_len > 0 && read_all_blocking(s->ctrl_in_fd, init_raw, init_len) != 0)) {
        free(init_raw);
        free(s);
        return 3;
    }
    gowaku_webview_v1_HostMessage init_msg = gowaku_webview_v1_HostMessage_init_zero;
    pb_istream_t istream = pb_istream_from_buffer(init_raw, init_len);
    if (!pb_decode(&istream, gowaku_webview_v1_HostMessage_fields, &init_msg) ||
        init_msg.which_payload != gowaku_webview_v1_HostMessage_init_tag) {
        free(init_raw);
        send_fatal(s, 3, "expected Init message");
        free(s);
        return 3;
    }
    free(init_raw);

    if (init_msg.payload.init.protocol_version != PROTOCOL_VERSION) {
        pb_release(gowaku_webview_v1_HostMessage_fields, &init_msg);
        send_fatal(s, 4, "protocol version mismatch");
        free(s);
        return 4;
    }
    if (init_msg.payload.init.width > 0) s->width = init_msg.payload.init.width;
    if (init_msg.payload.init.height > 0) s->height = init_msg.payload.init.height;
    if (init_msg.payload.init.scale > 0.0f) s->scale = init_msg.payload.init.scale;
    if (init_msg.payload.init.size_gen > 0) s->size_gen = init_msg.payload.init.size_gen;
    s->transport_mode = init_msg.payload.init.transport_mode;
    s->allow_scripts = init_msg.payload.init.allow_scripts ? 1 : 0;
    s->allow_external_net = init_msg.payload.init.allow_external_net ? 1 : 0;
    s->allow_local_files = init_msg.payload.init.allow_local_files ? 1 : 0;
    s->allow_popups = init_msg.payload.init.allow_popups ? 1 : 0;
    s->allow_downloads = init_msg.payload.init.allow_downloads ? 1 : 0;
    s->content_sizing = init_msg.payload.init.content_sizing ? 1 : 0;
    if (s->content_sizing) {
        uint8_t rnd[8] = {0};
        int rfd = open("/dev/urandom", O_RDONLY);
        if (rfd >= 0) {
            ssize_t got = read(rfd, rnd, sizeof(rnd));
            (void)got;
            close(rfd);
        }
        snprintf(s->sizing_prefix, sizeof(s->sizing_prefix),
                 "__gwv_sz_%02x%02x%02x%02x%02x%02x%02x%02x:",
                 rnd[0], rnd[1], rnd[2], rnd[3], rnd[4], rnd[5], rnd[6], rnd[7]);
    }
    s->allow_messaging = init_msg.payload.init.allow_messaging ? 1 : 0;
    s->max_message_bytes = init_msg.payload.init.max_message_bytes > 0
        ? init_msg.payload.init.max_message_bytes
        : 65536u;
    if (init_msg.payload.init.messaging_origin && init_msg.payload.init.messaging_origin[0] != '\0') {
        s->messaging_origin = strdup(init_msg.payload.init.messaging_origin);
    } else if (init_msg.payload.init.app_origin && init_msg.payload.init.app_origin[0] != '\0') {
        s->messaging_origin = strdup(init_msg.payload.init.app_origin);
    }
    if (s->allow_messaging) {
        uint8_t mrnd[8] = {0};
        int rfd = open("/dev/urandom", O_RDONLY);
        if (rfd >= 0) {
            ssize_t got = read(rfd, mrnd, sizeof(mrnd));
            (void)got;
            close(rfd);
        }
        snprintf(s->msg_token, sizeof(s->msg_token),
                 "%02x%02x%02x%02x%02x%02x%02x%02x",
                 mrnd[0], mrnd[1], mrnd[2], mrnd[3], mrnd[4], mrnd[5], mrnd[6], mrnd[7]);
        snprintf(s->msg_prefix, sizeof(s->msg_prefix), "__gwv_msg_%s:", s->msg_token);
    }
    if (init_msg.payload.init.app_origin && init_msg.payload.init.app_origin[0] != '\0') {
        s->app_origin = strdup(init_msg.payload.init.app_origin);
    }
    if (init_msg.payload.init.allowed_origins && init_msg.payload.init.allowed_origins[0] != '\0') {
        s->allowed_origins = strdup(init_msg.payload.init.allowed_origins);
    }
    if (s->transport_mode == TRANSPORT_SHM_DIRTY &&
        init_msg.payload.init.shm_name && init_msg.payload.init.shm_name[0] != '\0' &&
        init_msg.payload.init.shm_size >= 8192u) {
        int sfd = shm_open(init_msg.payload.init.shm_name, O_RDWR, 0);
        if (sfd >= 0) {
            void *p = mmap(NULL, init_msg.payload.init.shm_size, PROT_READ | PROT_WRITE, MAP_SHARED, sfd, 0);
            close(sfd);
            if (p != MAP_FAILED) {
                s->shm_ptr = (uint8_t *)p;
                s->shm_size = init_msg.payload.init.shm_size;
                s->shm_slot_size = s->shm_size / 2u;
            }
        }
    }

    cef_settings_t settings = {
        .size = sizeof(settings),
        .windowless_rendering_enabled = 1,
        .no_sandbox = 1,
        .log_severity = getenv("GOWAKU_WEBVIEW_DEBUG") ? LOGSEVERITY_DEFAULT : LOGSEVERITY_FATAL,
    };
    if (init_msg.payload.init.cache_dir && init_msg.payload.init.cache_dir[0] != '\0') {
        cef_str_from_utf8(init_msg.payload.init.cache_dir, &settings.root_cache_path);
    }
    pb_release(gowaku_webview_v1_HostMessage_fields, &init_msg);

#ifdef __APPLE__
    gowaku_mac_init();
    char fw_path[PATH_MAX];
    if (gowaku_mac_framework_path(fw_path, sizeof(fw_path)) == 0) {
        cef_str_from_utf8(fw_path, &settings.framework_dir_path);
    }
    char sub_path[PATH_MAX];
    if (gowaku_mac_subprocess_path(sub_path, sizeof(sub_path)) == 0) {
        cef_str_from_utf8(sub_path, &settings.browser_subprocess_path);
    }
#endif

    init_base(&s->app.base, sizeof(s->app));
    s->app.on_before_command_line_processing = app_on_before_cmd_line;

    if (!cef_initialize(&args, &settings, &s->app, NULL)) {
        cef_string_clear(&settings.root_cache_path);
#ifdef __APPLE__
        cef_string_clear(&settings.framework_dir_path);
        cef_string_clear(&settings.browser_subprocess_path);
#endif
        send_fatal(s, 5, "cef_initialize failed");
        free(s);
        return 5;
    }
    cef_string_clear(&settings.root_cache_path);
#ifdef __APPLE__
    cef_string_clear(&settings.framework_dir_path);
    cef_string_clear(&settings.browser_subprocess_path);
#endif

    /* Wire up per-session handlers. */
    init_base(&s->client.base.base, sizeof(s->client.base));
    s->client.sess = s;
    s->client.base.get_render_handler = client_get_render;
    s->client.base.get_display_handler = client_get_display;
    s->client.base.get_load_handler = client_get_load;
    s->client.base.get_life_span_handler = client_get_life;
    s->client.base.get_request_handler = client_get_request;
    s->client.base.get_download_handler = client_get_download;

    init_base(&s->render.base.base, sizeof(s->render.base));
    s->render.sess = s;
    s->render.base.get_view_rect = render_get_view_rect;
    s->render.base.get_screen_info = render_get_screen_info;
    s->render.base.on_paint = render_on_paint;

    init_base(&s->display.base.base, sizeof(s->display.base));
    s->display.sess = s;
    s->display.base.on_title_change = display_on_title;
    s->display.base.on_cursor_change = display_on_cursor_change;
    s->display.base.on_console_message = display_on_console_message;

    init_base(&s->load.base.base, sizeof(s->load.base));
    s->load.sess = s;
    s->load.base.on_loading_state_change = load_on_state_change;
    s->load.base.on_load_end = load_on_end;
    s->load.base.on_load_error = load_on_error;

    init_base(&s->life.base.base, sizeof(s->life.base));
    s->life.sess = s;
    s->life.base.on_before_close = life_on_before_close;
    s->life.base.on_before_popup = life_on_before_popup;

    init_base(&s->req_handler.base.base, sizeof(s->req_handler.base));
    s->req_handler.sess = s;
    s->req_handler.base.on_before_browse = req_on_before_browse;
    s->req_handler.base.get_resource_request_handler = req_get_res_req_handler;

    init_base(&s->res_req_handler.base.base, sizeof(s->res_req_handler.base));
    s->res_req_handler.sess = s;
    s->res_req_handler.base.on_before_resource_load = rrh_on_before_resource_load;
    s->res_req_handler.base.get_resource_handler = rrh_get_resource_handler;
    s->res_req_handler.base.on_resource_redirect = rrh_on_resource_redirect;

    init_base(&s->dl_handler.base.base, sizeof(s->dl_handler.base));
    s->dl_handler.sess = s;
    s->dl_handler.base.on_before_download = dl_on_before_download;

    cef_window_info_t winfo = {.size = sizeof(winfo), .windowless_rendering_enabled = 1};
    cef_browser_settings_t bsettings = {
        .size = sizeof(bsettings),
        .windowless_frame_rate = 60,
        .javascript = (s->allow_scripts || s->content_sizing) ? STATE_ENABLED : STATE_DISABLED,
    };
    cef_string_t start_url = {0};
    cef_str_from_utf8("about:blank", &start_url);
    s->browser = cef_browser_host_create_browser_sync(&winfo, &s->client.base, &start_url, &bsettings, NULL, NULL);
    cef_string_clear(&start_url);
    if (!s->browser) {
        send_fatal(s, 6, "cef_browser_host_create_browser_sync failed");
        cef_shutdown();
        free(s);
        return 6;
    }
    s->host = s->browser->get_host(s->browser);

    /* 3. Signal Ready. */
    {
        gowaku_webview_v1_HelperMessage ready = gowaku_webview_v1_HelperMessage_init_zero;
        ready.which_payload = gowaku_webview_v1_HelperMessage_ready_tag;
        if (send_helper_msg(s, &ready) != 0) {
            s->closing = 1;
            s->host->close_browser(s->host, 1);
        } else {
            s->ready = 1;
        }
    }

    fcntl(s->ctrl_in_fd, F_SETFL, O_NONBLOCK);
    read_buf_t rb = {0};

    while (!s->closed) {
#ifdef __APPLE__
        void *pool = gowaku_mac_pool_push();
#endif
        cef_do_message_loop_work();
#ifdef __APPLE__
        gowaku_mac_pool_pop(pool);
#endif
        if (!s->closing) {
            if (read_buf_ensure(&rb, 16384) == 0) {
                ssize_t n = read(s->ctrl_in_fd, rb.buf + rb.len, rb.cap - rb.len);
                if (n > 0) {
                    rb.len += (size_t)n;
                } else if (n == 0) {
                    s->closing = 1;
                    s->host->close_browser(s->host, 1);
                }
                /* Decode on every pass: held messages stay buffered with no new read. */
                if (n != 0) {
                    while (rb.len >= 4) {
                        uint32_t mlen = (uint32_t)rb.buf[0] | ((uint32_t)rb.buf[1] << 8) | ((uint32_t)rb.buf[2] << 16) | ((uint32_t)rb.buf[3] << 24);
                        if (mlen > MAX_CONTROL_BYTES) {
                            s->closing = 1;
                            s->host->close_browser(s->host, 1);
                            break;
                        }
                        if (rb.len < 4 + mlen) break;
                        gowaku_webview_v1_HostMessage hm = gowaku_webview_v1_HostMessage_init_zero;
                        pb_istream_t ms = pb_istream_from_buffer(rb.buf + 4, mlen);
                        if (pb_decode(&ms, gowaku_webview_v1_HostMessage_fields, &hm)) {
                            if (s->pointer_hold &&
                                (hm.which_payload == gowaku_webview_v1_HostMessage_mouse_tag ||
                                 hm.which_payload == gowaku_webview_v1_HostMessage_wheel_tag)) {
                                if (mono_ms() < s->pointer_hold_until_ms) {
                                    /* Leave it and everything after it buffered until the paint. */
                                    pb_release(gowaku_webview_v1_HostMessage_fields, &hm);
                                    break;
                                }
                                s->pointer_hold = 0;
                            }
                            handle_host_message(s, &hm);
                            pb_release(gowaku_webview_v1_HostMessage_fields, &hm);
                        }
                        size_t consumed = 4 + mlen;
                        memmove(rb.buf, rb.buf + consumed, rb.len - consumed);
                        rb.len -= consumed;
                    }
                }
            }
        }
        usleep(4000);
    }

    free(rb.buf);
    if (s->host) s->host->base.release(&s->host->base);
    if (s->browser) s->browser->base.release(&s->browser->base);
    cef_shutdown();
    if (s->shm_ptr) munmap(s->shm_ptr, s->shm_size);
    free(s->app_origin);
    free(s->allowed_origins);
    pthread_mutex_destroy(&s->res_mu);
    pthread_mutex_destroy(&s->ctrl_out_mu);
    close(s->ctrl_out_fd);
    close(s->frame_out_fd);
    free(s);
    return 0;
}
