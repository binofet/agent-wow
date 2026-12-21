#include "host_encoder.h"

#include <ffnvcodec/dynlink_cuda.h>
#include <ffnvcodec/nvEncodeAPI.h>

extern "C" {
#include <libavcodec/packet.h>
#include <libavformat/avformat.h>
#include <libavutil/error.h>
#include <libavutil/mem.h>
}

#include <array>
#include <cerrno>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <dlfcn.h>
#include <fcntl.h>
#include <limits>
#include <memory>
#include <span>
#include <stdexcept>
#include <string>
#include <sys/stat.h>
#include <unistd.h>
#include <utility>

namespace {
static_assert(sizeof(void*) == 8, "the interop host must be a 64-bit Linux process");
constexpr const char* DefaultGpuName = "NVIDIA GeForce RTX 4090";

// The exact Vulkan device name this stream must render and encode on. Another
// NVIDIA adapter can be named with WB_GPU_CAPTURE_DEVICE; the CUDA context is
// still matched to the producer's adapter by PCI address and UUID below.
const char* gpu_name() {
    const char* requested = std::getenv("WB_GPU_CAPTURE_DEVICE");
    return requested && *requested ? requested : DefaultGpuName;
}
constexpr unsigned CudaMemoryDedicated = 0x1; // CUDA_EXTERNAL_MEMORY_DEDICATED

// Constant H.264 bitrate in bits per second. WB_GPU_CAPTURE_BITRATE lowers it
// for a constrained uplink (live views); unset keeps the 2 Mbps default.
constexpr uint32_t DefaultBitrate = 2'000'000;
uint32_t capture_bitrate() {
    const char* requested = std::getenv("WB_GPU_CAPTURE_BITRATE");
    if(!requested || !*requested) return DefaultBitrate;
    char* end = nullptr;
    errno = 0;
    unsigned long long value = std::strtoull(requested, &end, 10);
    if(errno || *end || value < 100'000 || value > 50'000'000)
        throw std::runtime_error("WB_GPU_CAPTURE_BITRATE must be decimal bits per second, 100000..50000000");
    return static_cast<uint32_t>(value);
}

uint32_t capture_frame_limit(const WbHostEncoderInfo& info) {
    if(info.capture_mode==WB_HOST_ENCODER_UNLIMITED) {
        if(info.frame_limit)throw std::runtime_error("unlimited host encoder cannot have a frame limit");
        return 0;
    }
    if(info.capture_mode!=WB_HOST_ENCODER_BOUNDED)
        throw std::runtime_error("unsupported host encoder capture mode");
    if(info.frame_limit>WB_HOST_ENCODER_MAX_FRAME_LIMIT)
        throw std::runtime_error("host encoder frame limit exceeds 108000");
    return info.frame_limit?info.frame_limit:uint32_t{WB_HOST_ENCODER_FRAME_LIMIT};
}

void validate_frame_request(uint64_t frames,uint32_t frame_limit,uint64_t last_sequence,
                            uint64_t last_timestamp,uint64_t sequence,uint64_t timestamp) {
    if(frame_limit && frames>=frame_limit)
        throw std::runtime_error("host encoder frame limit was already reached");
    if(frames>std::numeric_limits<uint32_t>::max())
        throw std::runtime_error("host encoder NVENC frame index would overflow");
    if(frames && (last_sequence==std::numeric_limits<uint64_t>::max() ||
        sequence!=last_sequence+1 || timestamp<=last_timestamp))
        throw std::runtime_error("host encoder frame sequence or timestamp regressed or skipped");
}

struct Library {
    void* handle;
    explicit Library(const char* name) : handle(dlopen(name, RTLD_NOW | RTLD_LOCAL)) {
        if (!handle) throw std::runtime_error(dlerror());
    }
    ~Library() { dlclose(handle); }
    template<typename Function> Function* load(const char* name) const {
        auto pointer = reinterpret_cast<Function*>(dlsym(handle, name));
        if (!pointer) throw std::runtime_error(std::string("missing driver symbol ") + name);
        return pointer;
    }
};

struct ImportedFds {
    std::array<int, 3> fds;
    explicit ImportedFds(const WbHostEncoderInfo& info) : fds{info.memory_fd, info.ready_fd, info.returned_fd} {}
    ~ImportedFds() {
        for (size_t i = 0; i < fds.size(); ++i) {
            if (fds[i] < 0) continue;
            for (size_t other = i + 1; other < fds.size(); ++other)
                if (fds[other] == fds[i]) fds[other] = -1;
            close(fds[i]);
        }
    }
    void validate() const {
        if (fds[0] < 0 || fds[1] < 0 || fds[2] < 0 || fds[0] == fds[1] || fds[0] == fds[2] || fds[1] == fds[2])
            throw std::runtime_error("three distinct external descriptors are required");
    }
};

NV_ENC_BUFFER_FORMAT input_format(VkFormat format) {
    switch (format) {
    // NVENC names word order. On a little-endian host ABGR is RGBA bytes.
    case VK_FORMAT_R8G8B8A8_UNORM:
    case VK_FORMAT_R8G8B8A8_SRGB:
        return NV_ENC_BUFFER_FORMAT_ABGR;
    case VK_FORMAT_B8G8R8A8_UNORM:
    case VK_FORMAT_B8G8R8A8_SRGB:
        return NV_ENC_BUFFER_FORMAT_ARGB;
    default:
        throw std::runtime_error("only packed Vulkan RGBA and BGRA formats are supported");
    }
}

// Fixed default viewer layout, in native pixels. Cover the portrait and target,
// map, chat, and action bar on the encoder's copy only. Never scale this layout.
struct MaskRegion { size_t x, y, width, height; };
constexpr MaskRegion SceneMasks[] = {
    {0, 0, 458, 152}, {1096, 0, 184, 194}, {0, 468, 448, 252}, {144, 650, 1000, 70}
};
static_assert([] {
    for (auto box : SceneMasks)
        if (!box.width || !box.height || box.x + box.width > 1280 || box.y + box.height > 720)
            return false;
    return true;
}());

// Both observation profiles need independently decodable pictures, including
// the first one after entry. Only the masked profile changes any pixels.
struct SceneProfile {
    const char* name{};
    bool masked{};
    bool all_idr() const { return name != nullptr; }
};

SceneProfile scene_profile(const char* name, const WbHostEncoderInfo& info) {
    if (!name) return {};
    constexpr const char* masked = "filtered-720p-idr-v2";
    constexpr const char* full = "full-ui-720p-idr-v1";
    if (info.width != 1280 || info.height != 720 || info.pitch != 1280 * 4 ||
        info.output_format != WB_HOST_ENCODER_MATROSKA)
        throw std::runtime_error("unsupported filtered GPU layout");
    if (std::strcmp(name, masked) == 0) return {masked, true};
    if (std::strcmp(name, full) == 0) return {full, false};
    throw std::runtime_error("unknown GPU scene profile");
}

struct Cuda {
    Library driver{"libcuda.so.1"};
    tcuGetErrorName* error_name = driver.load<tcuGetErrorName>("cuGetErrorName");
    tcuCtxGetCurrent* get_current = driver.load<tcuCtxGetCurrent>("cuCtxGetCurrent");
    tcuCtxPushCurrent_v2* push = driver.load<tcuCtxPushCurrent_v2>("cuCtxPushCurrent_v2");
    tcuCtxPopCurrent_v2* pop = driver.load<tcuCtxPopCurrent_v2>("cuCtxPopCurrent_v2");
    tcuCtxDestroy_v2* destroy_context = driver.load<tcuCtxDestroy_v2>("cuCtxDestroy_v2");
    tcuMemFree_v2* free_memory = driver.load<tcuMemFree_v2>("cuMemFree_v2");
    tcuStreamSynchronize* sync_stream = driver.load<tcuStreamSynchronize>("cuStreamSynchronize");
    tcuStreamDestroy_v2* destroy_stream = driver.load<tcuStreamDestroy_v2>("cuStreamDestroy_v2");
    tcuDestroyExternalMemory* destroy_memory = driver.load<tcuDestroyExternalMemory>("cuDestroyExternalMemory");
    tcuDestroyExternalSemaphore* destroy_semaphore = driver.load<tcuDestroyExternalSemaphore>("cuDestroyExternalSemaphore");
    tcuWaitExternalSemaphoresAsync* wait = driver.load<tcuWaitExternalSemaphoresAsync>("cuWaitExternalSemaphoresAsync");
    tcuSignalExternalSemaphoresAsync* signal = driver.load<tcuSignalExternalSemaphoresAsync>("cuSignalExternalSemaphoresAsync");
    tcuMemcpyDtoDAsync_v2* copy = driver.load<tcuMemcpyDtoDAsync_v2>("cuMemcpyDtoDAsync_v2");
    // cuMemsetD2D32Async is not declared in the vendored subset of the driver API.
    typedef CUresult CUDAAPI Fill32(CUdeviceptr, size_t, unsigned int, size_t, size_t, CUstream);
    Fill32* fill_scene{};
    SceneProfile scene{};
    CUcontext context{};
    CUstream stream{};
    CUexternalMemory external{};
    CUexternalSemaphore ready{}, returned{};
    CUdeviceptr imported{}, input{};

    ~Cuda() { if (context) destroy_context(context); }

    void check(CUresult result, const char* step) const {
        if (result != CUDA_SUCCESS) {
            const char* name = nullptr;
            error_name(result, &name);
            throw std::runtime_error(std::string(step) + ": " + (name ? name : std::to_string(result)));
        }
    }

    void create_context(const WbHostEncoderInfo& info) {
        VkPhysicalDevicePCIBusInfoPropertiesEXT pci{};
        pci.sType = VK_STRUCTURE_TYPE_PHYSICAL_DEVICE_PCI_BUS_INFO_PROPERTIES_EXT;
        VkPhysicalDeviceIDProperties identity{};
        identity.sType = VK_STRUCTURE_TYPE_PHYSICAL_DEVICE_ID_PROPERTIES;
        identity.pNext = &pci;
        VkPhysicalDeviceProperties2 props{};
        props.sType = VK_STRUCTURE_TYPE_PHYSICAL_DEVICE_PROPERTIES_2;
        props.pNext = &identity;
        info.get_physical_device_properties2(info.physical_device, &props);
        if (props.properties.vendorID != 0x10de || std::strcmp(props.properties.deviceName, gpu_name()) != 0)
            throw std::runtime_error(std::string("the producer's Vulkan device is not ") + gpu_name());
        char bus[32];
        std::snprintf(bus, sizeof(bus), "%04x:%02x:%02x.%x", pci.pciDomain, pci.pciBus, pci.pciDevice, pci.pciFunction);
        check(driver.load<tcuInit>("cuInit")(0), "initialize CUDA");
        CUdevice device{};
        check(driver.load<tcuDeviceGetByPCIBusId>("cuDeviceGetByPCIBusId")(&device, bus), "match producer's Vulkan PCI adapter");
        CUuuid uuid{};
        check(driver.load<tcuDeviceGetUuid_v2>("cuDeviceGetUuid_v2")(&uuid, device), "read CUDA device UUID");
        static_assert(sizeof(uuid.bytes) == VK_UUID_SIZE);
        if (std::memcmp(uuid.bytes, identity.deviceUUID, sizeof(uuid.bytes)) != 0)
            throw std::runtime_error("CUDA/Vulkan UUID mismatch");
        check(driver.load<tcuCtxCreate_v2>("cuCtxCreate_v2")(&context, CU_CTX_SCHED_BLOCKING_SYNC, device), "create private CUDA context");
        CUcontext created{};
        check(pop(&created), "restore caller CUDA context after create");
        if (created != context) throw std::runtime_error("CUDA context stack changed at create");
    }

    void import(const WbHostEncoderInfo& info, ImportedFds& descriptors, size_t frame_bytes) {
        check(driver.load<tcuStreamCreate>("cuStreamCreate")(&stream, 0), "create interop CUDA stream");
        CUDA_EXTERNAL_MEMORY_HANDLE_DESC memory{};
        memory.type = CU_EXTERNAL_MEMORY_HANDLE_TYPE_OPAQUE_FD;
        memory.handle.fd = descriptors.fds[0];
        memory.size = info.allocation_size;
        memory.flags = CudaMemoryDedicated;
        check(driver.load<tcuImportExternalMemory>("cuImportExternalMemory")(&external, &memory), "import dedicated Vulkan allocation FD");
        descriptors.fds[0] = -1; // CUDA owns a successfully imported opaque FD.
        CUDA_EXTERNAL_MEMORY_BUFFER_DESC span{};
        span.size = frame_bytes;
        check(driver.load<tcuExternalMemoryGetMappedBuffer>("cuExternalMemoryGetMappedBuffer")(&imported, external, &span),
            "obtain the device-only pointer for the Vulkan buffer");
        auto import_semaphore = driver.load<tcuImportExternalSemaphore>("cuImportExternalSemaphore");
        auto import_one = [&](int& fd, CUexternalSemaphore& semaphore) {
            CUDA_EXTERNAL_SEMAPHORE_HANDLE_DESC description{};
            description.type = CU_EXTERNAL_SEMAPHORE_HANDLE_TYPE_OPAQUE_FD;
            description.handle.fd = fd;
            check(import_semaphore(&semaphore, &description), "import Vulkan binary semaphore FD");
            fd = -1;
        };
        import_one(descriptors.fds[1], ready);
        import_one(descriptors.fds[2], returned);
        check(driver.load<tcuMemAlloc_v2>("cuMemAlloc_v2")(&input, frame_bytes), "allocate documented NVENC CUDA input");
    }

    void configure_privacy(const WbHostEncoderInfo& info) {
        scene = scene_profile(std::getenv("WB_GPU_CAPTURE_PRIVACY"), info);
        if (scene.masked) fill_scene = driver.load<Fill32>("cuMemsetD2D32Async");
    }

    void transfer(size_t pitch, size_t height) const {
        CUDA_EXTERNAL_SEMAPHORE_WAIT_PARAMS wait_info{};
        check(wait(&ready, &wait_info, 1, stream), "wait for producer's Vulkan ready signal");
        check(copy(input, imported, pitch * height, stream), "copy RGBA/BGRA between device pointers");
        CUDA_EXTERNAL_SEMAPHORE_SIGNAL_PARAMS signal_info{};
        check(signal(&returned, &signal_info, 1, stream), "signal producer that its buffer can be reacquired");
        if (fill_scene) {
            // Pitch and offsets are bytes. Width counts 32-bit pixels. Opaque black
            // is the same word for both accepted little-endian formats.
            for (auto box : SceneMasks)
                check(fill_scene(input + box.y * pitch + box.x * 4, pitch, 0xff000000u,
                                 box.width, box.height, stream), "mask private viewer region");
        }
        check(sync_stream(stream), "synchronize device copy before NVENC consumes its input");
    }

    void release() const {
        if (stream) sync_stream(stream);
        if (returned) destroy_semaphore(returned);
        if (ready) destroy_semaphore(ready);
        if (input) free_memory(input);
        if (imported) free_memory(imported);
        if (external) destroy_memory(external);
        if (stream) destroy_stream(stream);
    }
};

struct CurrentContext {
    const Cuda& cuda;
    bool active = true;
    explicit CurrentContext(const Cuda& device) : cuda(device) {
        cuda.check(cuda.push(cuda.context), "select encoder's CUDA context on calling thread");
    }
    ~CurrentContext() {
        if (active) {
            CUcontext current{};
            if (cuda.get_current(&current) == CUDA_SUCCESS && current == cuda.context)
                cuda.pop(&current);
        }
    }
    void restore() {
        // Never pop a second context on unwind if this pop itself fails.
        active = false;
        CUcontext removed{};
        cuda.check(cuda.pop(&removed), "restore calling thread's prior CUDA context");
        if (removed != cuda.context) throw std::runtime_error("CUDA context stack changed during encoder call");
    }
};

void check_av(int result, const char* step) {
    if (result >= 0) return;
    char message[AV_ERROR_MAX_STRING_SIZE]{};
    av_strerror(result, message, sizeof(message));
    throw std::runtime_error(std::string(step) + ": " + message);
}

class EncodedOutput {
public:
    ~EncodedOutput() {
        av_packet_free(&packet_);
        avformat_free_context(format_);
        if (io_) {
            av_freep(&io_->buffer);
            avio_context_free(&io_);
        }
        if (file_) std::fclose(file_);
        if (fd_ >= 0) ::close(fd_);
    }

    void open(const WbHostEncoderInfo& info, std::span<const uint8_t> sequence_parameters) {
        fd_ = ::open(info.output_path, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0600);
        if (fd_ < 0)
            throw std::runtime_error(std::string("open fresh compressed output: ") + std::strerror(errno));
        if (info.output_format == WB_HOST_ENCODER_RAW_H264) {
            file_ = fdopen(fd_, "wb");
            if (!file_) throw std::runtime_error("open raw H.264 output stream");
            fd_ = -1; // The FILE now owns the descriptor.
            return;
        }
        open_matroska(info, sequence_parameters);
    }

    void write(std::span<const uint8_t> bytes, uint64_t timestamp, bool keyframe) {
        if (file_) {
            if (std::fwrite(bytes.data(), 1, bytes.size(), file_) != bytes.size())
                throw std::runtime_error("write compressed H.264 output");
            return;
        }
        if (bytes.size() > std::numeric_limits<int>::max() - AV_INPUT_BUFFER_PADDING_SIZE ||
            timestamp > std::numeric_limits<int64_t>::max())
            throw std::runtime_error("H.264 packet size or timestamp is out of Matroska muxer range");

        // Only compressed bytes leave NVENC. AVPacket owns its padded buffer
        // independently of the lifetime of the locked driver bitstream.
        av_packet_unref(packet_);
        check_av(av_new_packet(packet_, static_cast<int>(bytes.size())), "allocate compressed Matroska packet");
        std::memcpy(packet_->data, bytes.data(), bytes.size());
        packet_->stream_index = track_->index;
        packet_->pts = packet_->dts = static_cast<int64_t>(timestamp);
        packet_->flags = keyframe ? AV_PKT_FLAG_KEY : 0;
        av_packet_rescale_ts(packet_, Microseconds, track_->time_base);
        check_av(av_write_frame(format_, packet_), "mux compressed Matroska packet");
        check_av(io_->error, "write compressed Matroska packet");
    }

    void finish() {
        if (file_) {
            if (std::fclose(std::exchange(file_, nullptr)) != 0)
                throw std::runtime_error("close compressed H.264 output");
            return;
        }
        const int trailer = av_write_trailer(format_);
        avio_flush(io_);
        const int io_error = io_->error;
        const int close_error = ::close(std::exchange(fd_, -1)) < 0 ? errno : 0;
        check_av(trailer, "write Matroska trailer");
        check_av(io_error, "flush Matroska output");
        check_av(AVERROR(close_error), "close Matroska output");
    }

private:
    static constexpr AVRational Microseconds{1, 1'000'000};
    int fd_ = -1;
    FILE* file_ = nullptr;
    AVFormatContext* format_ = nullptr;
    AVIOContext* io_ = nullptr;
    AVStream* track_ = nullptr;
    AVPacket* packet_ = nullptr;

    // FFmpeg 6 accepts mutable bytes here; newer AVIO APIs accept const bytes.
    // The callback never modifies its compressed input in either API.
    template<class Byte> static int write_bytes(void* opaque, Byte* data, int size) {
        auto& output = *static_cast<EncodedOutput*>(opaque);
        int done = 0;
        while (done < size) {
            const ssize_t written = ::write(output.fd_, data + done, size - done);
            if (written < 0) {
                if (errno == EINTR) continue;
                return AVERROR(errno);
            }
            if (written == 0) return AVERROR(EIO);
            done += static_cast<int>(written);
        }
        return done;
    }

    static int64_t seek(void* opaque, int64_t offset, int mode) {
        auto& output = *static_cast<EncodedOutput*>(opaque);
        mode &= ~AVSEEK_FORCE;
        if (mode == AVSEEK_SIZE) {
            struct stat status{};
            return fstat(output.fd_, &status) == 0 ? status.st_size : AVERROR(errno);
        }
        const off_t position = lseek(output.fd_, offset, mode);
        return position >= 0 ? position : AVERROR(errno);
    }

    void open_matroska(const WbHostEncoderInfo& info, std::span<const uint8_t> sequence_parameters) {
        check_av(avformat_alloc_output_context2(&format_, nullptr, "matroska", nullptr), "create Matroska muxer");
        constexpr int buffer_size = 32 * 1024;
        auto* buffer = static_cast<uint8_t*>(av_malloc(buffer_size));
        if (!buffer) throw std::bad_alloc();
        io_ = avio_alloc_context(buffer, buffer_size, 1, this, nullptr, write_bytes, seek);
        if (!io_) {
            av_free(buffer);
            throw std::bad_alloc();
        }
        format_->pb = io_;
        format_->flags |= AVFMT_FLAG_CUSTOM_IO | AVFMT_FLAG_FLUSH_PACKETS;
        format_->avoid_negative_ts = AVFMT_AVOID_NEG_TS_DISABLED;
        track_ = avformat_new_stream(format_, nullptr);
        packet_ = av_packet_alloc();
        if (!track_ || !packet_) throw std::bad_alloc();

        track_->time_base = Microseconds;
        auto& codec = *track_->codecpar;
        codec.codec_id = AV_CODEC_ID_H264;
        codec.codec_type = AVMEDIA_TYPE_VIDEO;
        codec.width = info.width;
        codec.height = info.height;
        codec.extradata_size = static_cast<int>(sequence_parameters.size());
        codec.extradata = static_cast<uint8_t*>(av_mallocz(sequence_parameters.size() + AV_INPUT_BUFFER_PADDING_SIZE));
        if (!codec.extradata) throw std::bad_alloc();
        std::memcpy(codec.extradata, sequence_parameters.data(), sequence_parameters.size());
        // libavformat writes AVC codec private data and converts the Annex B
        // packet NAL units for Matroska. It may choose a coarser time base.
        AVDictionary* options=nullptr;
        const int configured=av_dict_set(&options,"cluster_time_limit","1000",0);
        if(configured<0) {
            av_dict_free(&options);
            check_av(configured,"set Matroska cluster time limit");
        }
        const int header=avformat_write_header(format_,&options);
        const bool unused=av_dict_count(options)!=0;
        av_dict_free(&options);
        check_av(header,"write Matroska header");
        if(unused)throw std::runtime_error("Matroska cluster time limit was not accepted");
        check_av(io_->error, "write Matroska header");
    }
};

struct Encoder {
    Library driver{"libnvidia-encode.so.1"};
    NV_ENCODE_API_FUNCTION_LIST api{};
    void* encoder{};
    NV_ENC_REGISTERED_PTR registration{};
    NV_ENC_INPUT_PTR mapped{};
    NV_ENC_OUTPUT_PTR output{};
    bool locked{};

    void check(NVENCSTATUS result, const char* step) const {
        if (result == NV_ENC_SUCCESS) return;
        auto detail = encoder && api.nvEncGetLastErrorString ? api.nvEncGetLastErrorString(encoder) : nullptr;
        throw std::runtime_error(std::string(step) + ": NVENC status=" + std::to_string(result) +
            (detail ? std::string(" ") + detail : ""));
    }

    void open(const WbHostEncoderInfo& info, const Cuda& cuda, NV_ENC_BUFFER_FORMAT format) {
        uint32_t version = 0;
        check(driver.load<decltype(NvEncodeAPIGetMaxSupportedVersion)>("NvEncodeAPIGetMaxSupportedVersion")(&version),
            "read NVENC driver API version");
        if (version < (NVENCAPI_MAJOR_VERSION << 4 | NVENCAPI_MINOR_VERSION))
            throw std::runtime_error("NVENC driver does not support the pinned codec headers");
        api.version = NV_ENCODE_API_FUNCTION_LIST_VER;
        check(driver.load<decltype(NvEncodeAPICreateInstance)>("NvEncodeAPICreateInstance")(&api), "load NVENC API table");
        NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS session{};
        session.version = NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS_VER;
        session.deviceType = NV_ENC_DEVICE_TYPE_CUDA;
        session.device = cuda.context;
        session.apiVersion = NVENCAPI_VERSION;
        check(api.nvEncOpenEncodeSessionEx(&session, &encoder), "open NVENC on matched CUDA context");

        NV_ENC_PRESET_CONFIG preset{};
        preset.version = NV_ENC_PRESET_CONFIG_VER;
        preset.presetCfg.version = NV_ENC_CONFIG_VER;
        constexpr auto tuning = NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY;
        check(api.nvEncGetEncodePresetConfigEx(encoder, NV_ENC_CODEC_H264_GUID, NV_ENC_PRESET_P1_GUID, tuning, &preset),
            "obtain synchronous no-reorder H.264 preset");
        auto& config = preset.presetCfg;
        // Only the filtered viewer is paced from individual compressed pictures.
        // No picture may reference entry UI or a skipped presentation slot.
        config.frameIntervalP = cuda.scene.all_idr() ? 0 : 1;
        config.gopLength = cuda.scene.all_idr() ? 1 : info.fps;
        config.rcParams.enableLookahead = 0;
        config.rcParams.zeroReorderDelay = 1;
        config.rcParams.rateControlMode = NV_ENC_PARAMS_RC_CBR;
        config.rcParams.averageBitRate = capture_bitrate();
        config.encodeCodecConfig.h264Config.idrPeriod = config.gopLength;
        config.encodeCodecConfig.h264Config.repeatSPSPPS = 1;
        NV_ENC_INITIALIZE_PARAMS init{};
        init.version = NV_ENC_INITIALIZE_PARAMS_VER;
        init.encodeGUID = NV_ENC_CODEC_H264_GUID;
        init.presetGUID = NV_ENC_PRESET_P1_GUID;
        init.tuningInfo = tuning;
        init.encodeWidth = init.darWidth = init.maxEncodeWidth = info.width;
        init.encodeHeight = init.darHeight = init.maxEncodeHeight = info.height;
        init.frameRateNum = info.fps;
        init.frameRateDen = 1;
        init.enablePTD = 1;
        init.encodeConfig = &config;
        check(api.nvEncInitializeEncoder(encoder, &init), "initialize synchronous H.264");

        NV_ENC_REGISTER_RESOURCE resource{};
        resource.version = NV_ENC_REGISTER_RESOURCE_VER;
        resource.resourceType = NV_ENC_INPUT_RESOURCE_TYPE_CUDADEVICEPTR;
        resource.resourceToRegister = reinterpret_cast<void*>(static_cast<uintptr_t>(cuda.input));
        resource.width = info.width;
        resource.height = info.height;
        resource.pitch = info.pitch;
        resource.bufferFormat = format;
        resource.bufferUsage = NV_ENC_INPUT_IMAGE;
        check(api.nvEncRegisterResource(encoder, &resource), "register GPU-only NVENC input");
        registration = resource.registeredResource;
        NV_ENC_CREATE_BITSTREAM_BUFFER bitstream{};
        bitstream.version = NV_ENC_CREATE_BITSTREAM_BUFFER_VER;
        check(api.nvEncCreateBitstreamBuffer(encoder, &bitstream), "create compressed bitstream buffer");
        output = bitstream.bitstreamBuffer;
    }

    std::span<const uint8_t> sequence_parameters(std::array<uint8_t, NV_MAX_SEQ_HDR_LEN>& buffer) const {
        uint32_t size = 0;
        NV_ENC_SEQUENCE_PARAM_PAYLOAD payload{};
        payload.version = NV_ENC_SEQUENCE_PARAM_PAYLOAD_VER;
        payload.inBufferSize = buffer.size();
        payload.spsppsBuffer = buffer.data();
        payload.outSPSPPSPayloadSize = &size;
        check(api.nvEncGetSequenceParams(encoder, &payload), "get NVENC H.264 SPS and PPS");
        if (!size || size > buffer.size()) throw std::runtime_error("invalid NVENC H.264 sequence header size");
        return {buffer.data(), size};
    }

    void encode(uint32_t width, uint32_t height, uint32_t pitch, uint32_t index, uint64_t timestamp,
                EncodedOutput& sink, bool independent) {
        NV_ENC_MAP_INPUT_RESOURCE map{};
        map.version = NV_ENC_MAP_INPUT_RESOURCE_VER;
        map.registeredResource = registration;
        check(api.nvEncMapInputResource(encoder, &map), "map registered CUDA input for NVENC");
        mapped = map.mappedResource;
        NV_ENC_PIC_PARAMS picture{};
        picture.version = NV_ENC_PIC_PARAMS_VER;
        picture.inputBuffer = mapped;
        picture.bufferFmt = map.mappedBufferFmt;
        picture.inputWidth = width;
        picture.inputHeight = height;
        picture.inputPitch = pitch;
        picture.outputBitstream = output;
        picture.pictureStruct = NV_ENC_PIC_STRUCT_FRAME;
        picture.frameIdx = index;
        picture.inputTimeStamp = timestamp;
        if (independent)
            picture.encodePicFlags = NV_ENC_PIC_FLAG_FORCEIDR | NV_ENC_PIC_FLAG_OUTPUT_SPSPPS;
        check(api.nvEncEncodePicture(encoder, &picture), "encode device frame");
        NV_ENC_LOCK_BITSTREAM bitstream{};
        bitstream.version = NV_ENC_LOCK_BITSTREAM_VER;
        bitstream.outputBitstream = output;
        check(api.nvEncLockBitstream(encoder, &bitstream), "await compressed output");
        locked = true;
        if (!bitstream.bitstreamSizeInBytes || bitstream.outputTimeStamp != timestamp)
            throw std::runtime_error("NVENC produced no packet for the requested frame timestamp");
        if (independent && bitstream.pictureType != NV_ENC_PIC_TYPE_IDR)
            throw std::runtime_error("filtered GPU picture was not independently decodable");
        sink.write({static_cast<const uint8_t*>(bitstream.bitstreamBufferPtr), bitstream.bitstreamSizeInBytes},
                   timestamp, bitstream.pictureType == NV_ENC_PIC_TYPE_IDR);
        check(api.nvEncUnlockBitstream(encoder, output), "unlock compressed output");
        locked = false;
        check(api.nvEncUnmapInputResource(encoder, mapped), "release input before next CUDA device copy");
        mapped = nullptr;
    }

    void finish() const {
        NV_ENC_PIC_PARAMS eos{};
        eos.version = NV_ENC_PIC_PARAMS_VER;
        eos.encodePicFlags = NV_ENC_PIC_FLAG_EOS;
        check(api.nvEncEncodePicture(encoder, &eos), "flush synchronous H.264");
    }

    void release() const {
        if (!encoder) return;
        if (locked) api.nvEncUnlockBitstream(encoder, output);
        if (mapped) api.nvEncUnmapInputResource(encoder, mapped);
        if (registration) api.nvEncUnregisterResource(encoder, registration);
        if (output) api.nvEncDestroyBitstreamBuffer(encoder, output);
        api.nvEncDestroyEncoder(encoder);
    }
};

int report(char* error, size_t capacity, const char* message) {
    if (error && capacity) std::snprintf(error, capacity, "%s", message);
    return WB_HOST_ENCODER_ERROR;
}

} // namespace

struct WbHostEncoder {
    Cuda cuda;
    Encoder encoder;
    EncodedOutput output;
    uint32_t width{}, height{}, pitch{}, frame_limit{};
    uint64_t frames{},last_sequence{},last_timestamp{};
    bool failed{};

    ~WbHostEncoder() {
        if (!cuda.context) return;
        try {
            CurrentContext current(cuda);
            encoder.release();
            cuda.release();
        } catch (...) {
            // There is no safe resource call after the private context becomes invalid.
        }
    }

    void open(const WbHostEncoderInfo& info, ImportedFds& fds, NV_ENC_BUFFER_FORMAT format,uint32_t limit) {
        width = info.width;
        height = info.height;
        pitch = info.pitch;
        frame_limit = limit;
        cuda.configure_privacy(info);
        cuda.create_context(info);
        CurrentContext current(cuda);
        cuda.import(info, fds, size_t(pitch) * height);
        encoder.open(info, cuda, format);
        std::array<uint8_t, NV_MAX_SEQ_HDR_LEN> sequence{};
        std::span<const uint8_t> sequence_parameters;
        if (info.output_format == WB_HOST_ENCODER_MATROSKA)
            sequence_parameters = encoder.sequence_parameters(sequence);
        current.restore();
        output.open(info, sequence_parameters);
    }
};

extern "C" int wb_host_encoder_open(const WbHostEncoderInfo* info, WbHostEncoder** result, char* error, size_t length) {
    if (result) *result = nullptr;
    if (!info) return report(error, length, "host encoder configuration is required");
    ImportedFds descriptors(*info);
    try {
        descriptors.validate();
        if (!result || !info->physical_device || !info->get_physical_device_properties2 || !info->output_path || !*info->output_path)
            throw std::runtime_error("producer physical device, next dispatch and fresh output path are required");
        if (info->width < 2 || info->width > 4096 || info->height < 2 || info->height > 4096 ||
            (info->width & 1) || (info->height & 1) || info->pitch != info->width * 4 ||
            info->allocation_size < uint64_t(info->pitch) * info->height || !info->fps || info->fps > 120)
            throw std::runtime_error("bounded even dimensions, a tight 4-byte pixel pitch and adequate dedicated allocation are required");
        if (info->output_format != WB_HOST_ENCODER_RAW_H264 && info->output_format != WB_HOST_ENCODER_MATROSKA)
            throw std::runtime_error("unsupported host encoder output format");
        const auto limit=capture_frame_limit(*info);
        auto format = input_format(info->format);
        auto consumer = std::make_unique<WbHostEncoder>();
        consumer->open(*info, descriptors, format,limit);
        *result = consumer.release();
        return WB_HOST_ENCODER_OK;
    } catch (const std::exception& exception) {
        return report(error, length, exception.what());
    }
}

extern "C" int wb_host_encoder_encode(WbHostEncoder* consumer, uint64_t sequence, uint64_t timestamp,
                                      char* error, size_t length) {
    if (!consumer || consumer->failed)
        return report(error, length, "host encoder is unavailable");
    try {
        validate_frame_request(consumer->frames,consumer->frame_limit,consumer->last_sequence,
                               consumer->last_timestamp,sequence,timestamp);
        CurrentContext current(consumer->cuda);
        consumer->cuda.transfer(consumer->pitch, consumer->height);
        consumer->encoder.encode(consumer->width, consumer->height, consumer->pitch,
                                 static_cast<uint32_t>(consumer->frames), timestamp, consumer->output,
                                 consumer->cuda.scene.all_idr());
        current.restore();
        consumer->last_sequence = sequence;
        consumer->last_timestamp = timestamp;
        ++consumer->frames;
        if (consumer->frames == 1 && consumer->cuda.scene.name)
            std::fprintf(stderr, "WB_GPU_PRIVACY %s\n", consumer->cuda.scene.name);
        return consumer->frame_limit && consumer->frames==consumer->frame_limit ? WB_HOST_ENCODER_COMPLETE : WB_HOST_ENCODER_OK;
    } catch (const std::exception& exception) {
        consumer->failed = true;
        return report(error, length, exception.what());
    }
}

extern "C" int wb_host_encoder_close(WbHostEncoder* consumer, char* error, size_t length) {
    std::unique_ptr<WbHostEncoder> owned(consumer);
    if (!owned) return WB_HOST_ENCODER_OK;
    try {
        if (owned->failed) throw std::runtime_error("encoder stopped after an earlier failed frame");
        if (owned->frames) {
            CurrentContext current(owned->cuda);
            owned->encoder.finish();
            current.restore();
        }
        owned->output.finish();
        return WB_HOST_ENCODER_OK;
    } catch (const std::exception& exception) {
        return report(error, length, exception.what());
    }
}
