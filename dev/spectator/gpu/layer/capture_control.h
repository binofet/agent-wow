#ifndef WB_CAPTURE_CONTROL_H
#define WB_CAPTURE_CONTROL_H

#include "../interop/host_encoder.h"

#include <cerrno>
#include <charconv>
#include <cstdlib>
#include <cstring>
#include <filesystem>
#include <fcntl.h>
#include <memory>
#include <stdexcept>
#include <string>
#include <sys/stat.h>
#include <unistd.h>

namespace wb_capture {

inline bool private_work_metadata(const struct stat& info,uid_t uid) {
    return S_ISDIR(info.st_mode) && info.st_uid==uid && (info.st_mode&0777)==0700;
}

inline bool stop_file_metadata(const struct stat& info,uid_t uid) {
    return S_ISREG(info.st_mode) && info.st_uid==uid && (info.st_mode&0777)==0600;
}

struct CaptureOptions {
    WbHostEncoderOutputFormat format=WB_HOST_ENCODER_RAW_H264;
    WbHostEncoderCaptureMode mode=WB_HOST_ENCODER_BOUNDED;
    uint32_t frame_limit=WB_HOST_ENCODER_FRAME_LIMIT;
    std::string stop_file;
};

inline CaptureOptions parse_capture_options(const char* format,const char* mode,
                                            const char* limit,const char* stop_file) {
    CaptureOptions result;
    if(format) {
        if(std::strcmp(format,"raw_h264")==0)result.format=WB_HOST_ENCODER_RAW_H264;
        else if(std::strcmp(format,"matroska")==0)result.format=WB_HOST_ENCODER_MATROSKA;
        else throw std::runtime_error("WB_GPU_CAPTURE_FORMAT must be raw_h264 or matroska");
    }
    if(mode) {
        if(std::strcmp(mode,"bounded")==0)result.mode=WB_HOST_ENCODER_BOUNDED;
        else if(std::strcmp(mode,"unlimited")==0)result.mode=WB_HOST_ENCODER_UNLIMITED;
        else throw std::runtime_error("WB_GPU_CAPTURE_MODE must be bounded or unlimited");
    }
    if(result.mode==WB_HOST_ENCODER_UNLIMITED) {
        if(limit)throw std::runtime_error("WB_GPU_CAPTURE_FRAME_LIMIT conflicts with unlimited mode");
        result.frame_limit=0;
    } else if(limit) {
        const auto end=limit+std::strlen(limit);
        const auto parsed=std::from_chars(limit,end,result.frame_limit);
        if(parsed.ec!=std::errc{} || parsed.ptr!=end || !result.frame_limit ||
           result.frame_limit>WB_HOST_ENCODER_MAX_FRAME_LIMIT)
            throw std::runtime_error("WB_GPU_CAPTURE_FRAME_LIMIT must be decimal 1..108000");
    }
    if(stop_file) {
        if(!*stop_file)throw std::runtime_error("WB_GPU_CAPTURE_STOP_FILE cannot be empty");
        result.stop_file=stop_file;
    }
    if(result.mode==WB_HOST_ENCODER_UNLIMITED && result.stop_file.empty())
        throw std::runtime_error("unlimited mode requires WB_GPU_CAPTURE_STOP_FILE");
    return result;
}

inline CaptureOptions capture_options() {
    return parse_capture_options(std::getenv("WB_GPU_CAPTURE_FORMAT"),std::getenv("WB_GPU_CAPTURE_MODE"),
                                 std::getenv("WB_GPU_CAPTURE_FRAME_LIMIT"),std::getenv("WB_GPU_CAPTURE_STOP_FILE"));
}

class StopFile {
public:
    explicit StopFile(const std::string& path) {
        const std::filesystem::path wanted(path);
        std::unique_ptr<char,decltype(&std::free)> cwd(getcwd(nullptr,0),&std::free);
        if(!cwd)throw std::runtime_error("cannot identify capture working directory");
        if(!wanted.is_absolute() || wanted!=wanted.lexically_normal() || wanted.filename().empty() ||
           wanted.parent_path()!=std::filesystem::path(cwd.get()))
            throw std::runtime_error("capture stop file must be a direct absolute child of private WORK");
        name_=wanted.filename().string();
        directory_=open(".",O_RDONLY|O_DIRECTORY|O_CLOEXEC|O_NOFOLLOW);
        if(directory_<0)throw std::runtime_error("cannot open capture working directory");
        struct stat info{};
        if(fstat(directory_,&info)<0 || !private_work_metadata(info,getuid())) {
            close(directory_);directory_=-1;
            throw std::runtime_error("capture WORK must be a current-UID 0700 directory");
        }
    }

    ~StopFile(){if(directory_>=0)close(directory_);}
    StopFile(const StopFile&)=delete;
    StopFile& operator=(const StopFile&)=delete;

    bool requested() const {
        struct stat work{};
        if(fstat(directory_,&work)<0 || !private_work_metadata(work,getuid()))
            throw std::runtime_error("capture WORK ownership or private mode changed");
        const int marker=openat(directory_,name_.c_str(),O_RDONLY|O_CLOEXEC|O_NOFOLLOW|O_NONBLOCK);
        if(marker<0) {
            if(errno==ENOENT)return false;
            throw std::runtime_error("capture stop file cannot be opened without following links");
        }
        struct stat info{};
        const bool valid=fstat(marker,&info)==0 && stop_file_metadata(info,getuid());
        const int closed=close(marker);
        if(!valid || closed<0)
            throw std::runtime_error("capture stop file must be a current-UID 0600 regular non-symlink");
        return true;
    }

private:
    int directory_=-1;
    std::string name_;
};

} // namespace wb_capture
#endif
