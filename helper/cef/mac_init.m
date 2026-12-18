#import <Cocoa/Cocoa.h>
#import <mach-o/dyld.h>
#include "mac_init.h"
#include <libgen.h>
#include <limits.h>
#include <stdio.h>
#include <string.h>

@protocol CrAppProtocol
- (BOOL)isHandlingSendEvent;
@end

@protocol CrAppControlProtocol <CrAppProtocol>
- (void)setHandlingSendEvent:(BOOL)handlingSendEvent;
@end

@interface GowakuCEFApplication : NSApplication <CrAppControlProtocol> {
@private
    BOOL handlingSendEvent_;
}
@end

@implementation GowakuCEFApplication
- (BOOL)isHandlingSendEvent {
    return handlingSendEvent_;
}
- (void)setHandlingSendEvent:(BOOL)handlingSendEvent {
    handlingSendEvent_ = handlingSendEvent;
}
- (void)sendEvent:(NSEvent *)event {
    BOOL wasHandling = handlingSendEvent_;
    handlingSendEvent_ = YES;
    [super sendEvent:event];
    handlingSendEvent_ = wasHandling;
}
@end

void gowaku_mac_init(void) {
    @autoreleasepool {
        NSApplication *app = [GowakuCEFApplication sharedApplication];
        /* Keep the background helper out of the Dock and menu bar. */
        [app setActivationPolicy:NSApplicationActivationPolicyProhibited];
    }
}

void *gowaku_mac_pool_push(void) {
    return (void *)[[NSAutoreleasePool alloc] init];
}

void gowaku_mac_pool_pop(void *pool) {
    if (pool) {
        [(NSAutoreleasePool *)pool drain];
    }
}

static int resolve_bundle_relative(const char *rel, char *buf, size_t len) {
    char exe[PATH_MAX];
    uint32_t size = sizeof(exe);
    if (_NSGetExecutablePath(exe, &size) != 0) return -1;
    char resolved[PATH_MAX];
    if (!realpath(exe, resolved)) return -1;
    char *dir = dirname(resolved);
    int n = snprintf(buf, len, "%s/%s", dir, rel);
    return (n > 0 && (size_t)n < len) ? 0 : -1;
}

int gowaku_mac_framework_path(char *buf, size_t len) {
    return resolve_bundle_relative("../Frameworks/Chromium Embedded Framework.framework", buf, len);
}

int gowaku_mac_subprocess_path(char *buf, size_t len) {
    return resolve_bundle_relative("../Frameworks/GowakuWebViewHelper (Renderer).app/Contents/MacOS/GowakuWebViewHelper (Renderer)", buf, len);
}
