#ifndef GOWAKU_WEBVIEW_MAC_INIT_H
#define GOWAKU_WEBVIEW_MAC_INIT_H

#include <stddef.h>

void gowaku_mac_init(void);
void *gowaku_mac_pool_push(void);
void gowaku_mac_pool_pop(void *pool);
int gowaku_mac_framework_path(char *buf, size_t len);
int gowaku_mac_subprocess_path(char *buf, size_t len);

#endif
