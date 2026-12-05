#ifndef WB_HOST_ENCODER_H
#define WB_HOST_ENCODER_H

#include <stddef.h>
#include <stdint.h>
#include <vulkan/vulkan.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct WbHostEncoder WbHostEncoder;

enum WbHostEncoderResult {
    WB_HOST_ENCODER_ERROR = -1,
    WB_HOST_ENCODER_OK = 0,
    WB_HOST_ENCODER_COMPLETE = 1,
    WB_HOST_ENCODER_FRAME_LIMIT = 60, /* Default when frame_limit is zero. */
    WB_HOST_ENCODER_MAX_FRAME_LIMIT = 108000,
};

typedef enum WbHostEncoderOutputFormat {
    WB_HOST_ENCODER_RAW_H264 = 0,
    WB_HOST_ENCODER_MATROSKA = 1,
} WbHostEncoderOutputFormat;

typedef enum WbHostEncoderCaptureMode {
    WB_HOST_ENCODER_BOUNDED = 0,
    WB_HOST_ENCODER_UNLIMITED = 1,
} WbHostEncoderCaptureMode;

typedef struct WbHostEncoderInfo {
    VkPhysicalDevice physical_device;
    PFN_vkGetPhysicalDeviceProperties2 get_physical_device_properties2;
    VkDeviceSize allocation_size;
    uint32_t width;
    uint32_t height;
    uint32_t pitch;
    uint32_t fps;
    VkFormat format;
    int memory_fd;
    int ready_fd;
    int returned_fd;
    const char* output_path;
    WbHostEncoderOutputFormat output_format;
    uint32_t frame_limit;
    WbHostEncoderCaptureMode capture_mode;
} WbHostEncoderInfo;

/* open consumes every supplied nonnegative descriptor, including on failure.
 * memory_fd names a dedicated OPAQUE_FD buffer bound at offset zero, with tightly
 * packed RGBA or BGRA UNORM/SRGB pixels (pitch = width * 4). Semaphore FDs are
 * distinct OPAQUE_FD binary semaphores. The original Vulkan objects stay owned
 * by the producer. The physical-device query must be the layer's next dispatch.
 * BOUNDED with frame_limit zero retains the default of 60 frames. UNLIMITED
 * requires frame_limit zero and continues until close; mode and limit conflicts
 * are rejected. Producer and consumer must use the same version of this struct.
 * error may be NULL. All API calls for a handle must be serialized by the caller.
 */
int wb_host_encoder_open(const WbHostEncoderInfo* info, WbHostEncoder** result, char* error, size_t error_size);

/* Submit the Vulkan release and ready signal before calling. CUDA waits for
 * ready and signals returned after the device copy. The next Vulkan frame waits
 * on returned and reacquires the buffer from VK_QUEUE_FAMILY_EXTERNAL.
 * Sequences must be consecutive and timestamps strictly increasing. Matroska
 * uses timestamp_us as elapsed time from the caller's monotonic capture origin,
 * rounded to the muxer's time base. The encoder does not choose a new origin.
 * With no frame reordering, PTS equals DTS. Raw H.264 has no container clock.
 * COMPLETE means the configured bounded frame limit reached the output stream.
 * Unlimited mode still refuses to wrap the NVENC uint32 frame index.
 * On ERROR or COMPLETE submit no further frames.
 */
int wb_host_encoder_encode(WbHostEncoder* encoder, uint64_t sequence, uint64_t timestamp_us,
                           char* error, size_t error_size);

/* Flush, write the container trailer if applicable, and check the file close.
 * Wait for producer queue use before destroying the original Vulkan handles.
 * A failed run can leave a partial output. */
int wb_host_encoder_close(WbHostEncoder* encoder, char* error, size_t error_size);

#ifdef __cplusplus
}
#endif

#endif
