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
#include "include/capi/cef_frame_capi.h"
#include "include/capi/cef_life_span_handler_capi.h"
#include "include/capi/cef_load_handler_capi.h"
#include "include/capi/cef_render_handler_capi.h"

#include "pb_decode.h"
#include "pb_encode.h"
#include "webview.pb.h"

#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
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

struct session_s {
    int ctrl_in_fd;
    int ctrl_out_fd;
    int frame_out_fd;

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

    cef_app_t app;
    client_wrap_t client;
    render_wrap_t render;
    display_wrap_t display;
    load_wrap_t load;
    life_wrap_t life;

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
    int rc = write_all(s->ctrl_out_fd, buf, 4 + stream.bytes_written);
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
    cef_str_from_utf8("Vulkan", &v);
    cmd_line->append_switch_with_value(cmd_line, &k, &v);
    cef_string_clear(&k);
    cef_string_clear(&v);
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
    gowaku_webview_v1_HelperMessage msg = gowaku_webview_v1_HelperMessage_init_zero;
    msg.which_payload = gowaku_webview_v1_HelperMessage_navigated_tag;
    msg.payload.navigated.nav_gen = w->sess->nav_gen;
    msg.payload.navigated.url = u8;
    (void)send_helper_msg(w->sess, &msg);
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
            s->size_gen = msg->payload.resize.size_gen;
            s->width = msg->payload.resize.width;
            s->height = msg->payload.resize.height;
            s->scale = msg->payload.resize.scale > 0.0f ? msg->payload.resize.scale : 1.0f;
            h->notify_screen_info_changed(h);
            h->was_resized(h);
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
        h->was_hidden(h, msg->payload.set_hidden.hidden ? 1 : 0);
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

    cef_settings_t settings = {.size = sizeof(settings), .windowless_rendering_enabled = 1, .no_sandbox = 1};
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

    init_base(&s->render.base.base, sizeof(s->render.base));
    s->render.sess = s;
    s->render.base.get_view_rect = render_get_view_rect;
    s->render.base.get_screen_info = render_get_screen_info;
    s->render.base.on_paint = render_on_paint;

    init_base(&s->display.base.base, sizeof(s->display.base));
    s->display.sess = s;
    s->display.base.on_title_change = display_on_title;
    s->display.base.on_cursor_change = display_on_cursor_change;

    init_base(&s->load.base.base, sizeof(s->load.base));
    s->load.sess = s;
    s->load.base.on_loading_state_change = load_on_state_change;
    s->load.base.on_load_end = load_on_end;
    s->load.base.on_load_error = load_on_error;

    init_base(&s->life.base.base, sizeof(s->life.base));
    s->life.sess = s;
    s->life.base.on_before_close = life_on_before_close;

    cef_window_info_t winfo = {.size = sizeof(winfo), .windowless_rendering_enabled = 1};
    cef_browser_settings_t bsettings = {.size = sizeof(bsettings), .windowless_frame_rate = 60};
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
                            handle_host_message(s, &hm);
                            pb_release(gowaku_webview_v1_HostMessage_fields, &hm);
                        }
                        size_t consumed = 4 + mlen;
                        memmove(rb.buf, rb.buf + consumed, rb.len - consumed);
                        rb.len -= consumed;
                    }
                } else if (n == 0) {
                    s->closing = 1;
                    s->host->close_browser(s->host, 1);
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
    close(s->ctrl_out_fd);
    close(s->frame_out_fd);
    free(s);
    return 0;
}
