// Exercise the production output writer without constructing a GPU encoder.
#include "../host_encoder.cpp"

extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/frame.h>
}

namespace {

constexpr std::array<uint64_t, 3> CaptureUs{200100, 233889, 523612};
constexpr std::array<int64_t, 3> ExpectedMs{200, 234, 524};

void require(bool condition, const char* message) {
    if (!condition) throw std::runtime_error(message);
}

struct Input {
    AVFormatContext* context{};

    ~Input() { avformat_close_input(&context); }

    void open(const char* path, const char* format_name) {
        const auto* format = av_find_input_format(format_name);
        require(format != nullptr, "required demuxer is unavailable");
        AVDictionary* options = nullptr;
        check_av(av_dict_set(&options, "protocol_whitelist", "file", 0), "restrict input to local files");
        const int opened = avformat_open_input(&context, path, format, &options);
        av_dict_free(&options);
        check_av(opened, "open local video input");
    }

    const AVStream& h264_track() const {
        require(context->nb_streams == 1, "expected exactly one stream");
        const auto& stream = *context->streams[0];
        require(stream.codecpar->codec_type == AVMEDIA_TYPE_VIDEO && stream.codecpar->codec_id == AV_CODEC_ID_H264,
                "expected one H.264 video stream");
        return stream;
    }
};

struct Decode {
    AVCodecContext* context{};
    AVFrame* frame{};
    size_t received{};
    std::array<int64_t,3> expected=ExpectedMs;

    ~Decode() {
        av_frame_free(&frame);
        avcodec_free_context(&context);
    }

    void open(const AVStream& stream) {
        const auto* codec = avcodec_find_decoder_by_name("h264");
        require(codec != nullptr, "FFmpeg software H.264 decoder is unavailable");
        context = avcodec_alloc_context3(codec);
        frame = av_frame_alloc();
        if (!context || !frame) throw std::bad_alloc();
        check_av(avcodec_parameters_to_context(context, stream.codecpar), "configure software decoder");
        context->thread_count = 1;
        context->pkt_timebase = stream.time_base;
        check_av(avcodec_open2(context, codec, nullptr), "open software decoder");
    }

    void send(const AVPacket* packet) {
        check_av(avcodec_send_packet(context, packet), "send H.264 to software decoder");
        for (;;) {
            const int result = avcodec_receive_frame(context, frame);
            if (result == AVERROR(EAGAIN) && packet) return;
            if (result == AVERROR_EOF && !packet) return;
            check_av(result, "receive decoded H.264 frame");
            require(received < expected.size(), "extra decoded frame");
            require(frame->best_effort_timestamp == expected[received], "decoded frame timestamp changed");
            require(frame->width == context->width && frame->height == context->height && frame->data[0],
                    "decoded frame pixels or size are missing");
            ++received;
            av_frame_unref(frame);
        }
    }
};

void write_and_verify(const char* input_path, const char* output_path,bool live_check) {
    auto capture_us=CaptureUs;
    auto expected_ms=ExpectedMs;
    if(live_check) {
        capture_us.back()=1'523'612;
        expected_ms.back()=1524;
    }
    Input input;
    input.open(input_path, "h264");
    check_av(avformat_find_stream_info(input.context, nullptr), "read synthetic Annex B H.264 stream metadata");
    const auto& raw = *input.h264_track().codecpar;
    require(raw.width > 0 && raw.height > 0 && raw.extradata && raw.extradata_size >= 7,
            "synthetic H.264 source has no dimensions or SPS/PPS");

    auto free_packet = [](AVPacket* packet) { av_packet_free(&packet); };
    std::unique_ptr<AVPacket, decltype(free_packet)> packet(av_packet_alloc(), free_packet);
    if (!packet) throw std::bad_alloc();

    WbHostEncoderInfo config{};
    config.width = raw.width;
    config.height = raw.height;
    config.output_path = output_path;
    config.output_format = WB_HOST_ENCODER_MATROSKA;
    {
        EncodedOutput output;
        output.open(config, {raw.extradata, static_cast<size_t>(raw.extradata_size)});
        for (size_t i = 0; i < capture_us.size(); ++i) {
            check_av(av_read_frame(input.context, packet.get()), "demux consecutive synthetic H.264 packet");
            require(packet->stream_index == 0 && packet->size > 0, "synthetic H.264 packet is missing");
            const bool keyframe = (packet->flags & AV_PKT_FLAG_KEY) != 0;
            require(i != 0 || keyframe, "first synthetic H.264 packet must be a keyframe");
            output.write({packet->data, static_cast<size_t>(packet->size)}, capture_us[i], keyframe);
            av_packet_unref(packet.get());
        }
        if(live_check) {
            Input prefix;
            prefix.open(output_path,"matroska");
            check_av(av_read_frame(prefix.context,packet.get()),"read live Matroska cluster before close");
            require(packet->pts==expected_ms.front(),"live Matroska first PTS changed");
            require(prefix.h264_track().codecpar->width==raw.width &&
                    prefix.h264_track().codecpar->height==raw.height,"live Matroska dimensions changed");
            av_packet_unref(packet.get());
        }
        output.finish();
    }

    struct stat status{};
    require(lstat(output_path, &status) == 0 && S_ISREG(status.st_mode) && status.st_size > 0 &&
                    (status.st_mode & 0777) == 0600,
            "finalized Matroska output must be a nonempty private regular file");
    Input readback;
    readback.open(output_path, "matroska");
    // Before reading packets, libavformat must already see the seekable trailer's
    // duration writeback from the track ending at the last timestamp.
    const int64_t duration = readback.context->duration;
    require(duration >= expected_ms.back() * 1000, "missing or short Matroska duration in the finalized header");
    // The Matroska block carries a video PTS. Let FFmpeg's H.264 stream probe
    // establish zero reorder delay before checking its inferred packet DTS.
    check_av(avformat_find_stream_info(readback.context, nullptr), "probe muxed H.264 for DTS readback");
    const auto& track = readback.h264_track();
    const auto& muxed = *track.codecpar;
    require(track.time_base.num == 1 && track.time_base.den == 1000 &&
            muxed.width == raw.width && muxed.height == raw.height &&
            muxed.extradata && muxed.extradata_size >= 7 && muxed.extradata[0] == 1,
            "Matroska dimension, timestamp base, or AVC codec header mismatch");

    Decode decoder;
    decoder.expected=expected_ms;
    decoder.open(track);
    for (size_t i = 0; i < expected_ms.size(); ++i) {
        check_av(av_read_frame(readback.context, packet.get()), "read Matroska packet back");
        require(packet->stream_index == 0, "unexpected stream in Matroska packet");
        const int64_t expected = expected_ms[i];
        if (packet->pts != expected || packet->dts != expected)
            throw std::runtime_error("Matroska packet " + std::to_string(i + 1) + " expected PTS and DTS " +
                std::to_string(expected) + " ms, got PTS " + std::to_string(packet->pts) + " and DTS " +
                std::to_string(packet->dts));
        decoder.send(packet.get());
        av_packet_unref(packet.get());
    }
    require(av_read_frame(readback.context, packet.get()) == AVERROR_EOF, "expected clean EOF after three packets");
    decoder.send(nullptr);
    require(decoder.received == expected_ms.size(), "software decoder did not receive all three frames");
    std::printf("Matroska PASS: %zux%zu, pts=dts=%lld,%lld,%lldms, duration=%lldus, decoded=%zu, bytes=%lld live_prefix=%d\n",
                static_cast<size_t>(muxed.width), static_cast<size_t>(muxed.height),
                static_cast<long long>(expected_ms[0]),static_cast<long long>(expected_ms[1]),
                static_cast<long long>(expected_ms[2]),static_cast<long long>(duration),
                decoder.received, static_cast<long long>(status.st_size),live_check?1:0);
}

} // namespace

int main(int argc, char** argv) {
    const bool live_check=argc==4 && std::strcmp(argv[1],"--live-check")==0;
    if (argc != 3 && !live_check) {
        std::fputs("usage: mux-test [--live-check] SYNTHETIC_ANNEXB_H264 FRESH_OUTPUT_MKV\n", stderr);
        return 2;
    }
    try {
        write_and_verify(argv[live_check?2:1], argv[live_check?3:2],live_check);
        return 0;
    } catch (const std::exception& error) {
        std::fprintf(stderr, "Matroska test failed: %s\n", error.what());
        return 1;
    }
}
