// macOS CEF subprocess entry point (Renderer, GPU, Plugin, Alerts).
#include "include/cef_api_hash.h"
#include "include/capi/cef_app_capi.h"

int main(int argc, char **argv) {
    cef_main_args_t args = {argc, argv};
    cef_api_hash(CEF_API_VERSION, 0);
    return cef_execute_process(&args, NULL, NULL);
}
