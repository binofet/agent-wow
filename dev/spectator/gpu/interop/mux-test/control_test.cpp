// These checks exercise production capture controls without constructing a GPU encoder.
#include "../host_encoder.cpp"
#include "../../layer/capture_control.h"
#include "../../frame_timing.h"

#include <filesystem>
#include <functional>

namespace {
bool cleanup_failed=false;
void require(bool condition,const char* message) {
    if(!condition)throw std::runtime_error(message);
}

template<class Function> void refuses(Function operation,const char* message) {
    bool failed=false;
    try { operation(); } catch(const std::runtime_error&) { failed=true; }
    require(failed,message);
}

void modes() {
    using wb_capture::parse_capture_options;
    auto defaults=parse_capture_options(nullptr,nullptr,nullptr,nullptr);
    require(defaults.mode==WB_HOST_ENCODER_BOUNDED && defaults.frame_limit==60 &&
            defaults.format==WB_HOST_ENCODER_RAW_H264,"old default capture controls changed");
    auto unlimited=parse_capture_options("matroska","unlimited",nullptr,"/fixture/.gpu-stop");
    require(unlimited.mode==WB_HOST_ENCODER_UNLIMITED && unlimited.frame_limit==0 &&
            unlimited.format==WB_HOST_ENCODER_MATROSKA,"explicit unlimited capture controls were lost");
    refuses([]{parse_capture_options(nullptr,"unlimited","0","/fixture/.gpu-stop");},"unlimited accepted a frame-limit variable");
    refuses([]{parse_capture_options(nullptr,"unlimited",nullptr,nullptr);},"unlimited accepted no stop file");
    refuses([]{parse_capture_options(nullptr,"unlimited",nullptr,"");},"unlimited accepted an empty stop file");
    refuses([]{parse_capture_options(nullptr,"other",nullptr,nullptr);},"unknown capture mode was accepted");
    for(const char* text:{"","0","-1","+1"," 1","108001","4294967296","1x"})
        refuses([&]{parse_capture_options(nullptr,"bounded",text,nullptr);},"invalid bounded limit was accepted");
    require(parse_capture_options(nullptr,"bounded","108000",nullptr).frame_limit==108000,"valid bounded maximum was refused");

    WbHostEncoderInfo info{};
    require(capture_frame_limit(info)==60,"zero-initialized API no longer has a 60-frame default");
    info.capture_mode=WB_HOST_ENCODER_UNLIMITED;
    require(capture_frame_limit(info)==0,"API unlimited mode has an implicit cap");
    info.frame_limit=60;
    refuses([&]{capture_frame_limit(info);},"API unlimited mode accepted a conflicting limit");
    info.frame_limit=0;info.capture_mode=static_cast<WbHostEncoderCaptureMode>(2);
    refuses([&]{capture_frame_limit(info);},"API unknown mode was accepted");
    info.capture_mode=WB_HOST_ENCODER_BOUNDED;info.frame_limit=108001;
    refuses([&]{capture_frame_limit(info);},"API oversized bounded limit was accepted");
}

void frame_timing() {
    using namespace wb_capture;
    const PreviousPresent empty{};
    require(empty.next(1,80,10).game==-1,"invented time before first Present");
    const PreviousPresent previous{6,100,180,200};
    auto timing=previous.next(7,500,10'000'000);
    require(timing.interval==40 && timing.native==2 && timing.game==30,"incorrect Present attribution");
    require(previous.next(8,500,10'000'000).interval==-1,"combined nonadjacent Presents");
    require(elapsed_us(500,300,10)==-1 && elapsed_us(-1,300,10)==-1,"invalid sample was counted");
    require(elapsed_us(100,379237380,10'000'000)==37'923'728,"long gap truncated");
    timing.lock=4;timing.pace=0;timing.flush=37'923'728;timing.queue=3;
    char text[192]{};
    PresentTiming parsed;
    require(timing.format(text,sizeof(text))>0 && parsed.parse(text),"timing marker round trip failed");
    require(parsed.interval==40 && parsed.game==30 && parsed.native==2 && parsed.lock==4 &&
            parsed.pace==0 && parsed.flush==37'923'728 && parsed.queue==3,"timing fields shifted");
    require(!parsed.parse(":1:2:3:4:5:6") && !parsed.parse(":1:2:3:4:5:6:7:8"),"wrong timing field count");
}

void frame_indices() {
    validate_frame_request(0,0,0,0,1,0);
    validate_frame_request(108001,0,108001,9,108002,10);
    const auto largest=uint64_t{std::numeric_limits<uint32_t>::max()};
    validate_frame_request(largest,0,largest,9,largest+1,10);
    refuses([&]{validate_frame_request(largest+1,0,largest+1,9,largest+2,10);},"NVENC index overflow was accepted");
    refuses([]{validate_frame_request(60,60,60,9,61,10);},"bounded limit was ignored");
    refuses([]{validate_frame_request(1,0,1,9,3,10);},"skipped frame sequence was accepted");
    refuses([]{validate_frame_request(1,0,1,9,2,9);},"non-increasing frame timestamp was accepted");
    refuses([]{validate_frame_request(1,0,std::numeric_limits<uint64_t>::max(),9,0,10);},"sequence wrap was accepted");
}

struct PrivateWork {
    int previous=-1;
    std::filesystem::path path;
    PrivateWork() {
        previous=open(".",O_RDONLY|O_DIRECTORY|O_CLOEXEC);
        require(previous>=0,"cannot save the test working directory");
        char pattern[]="/tmp/wb-capture-control-XXXXXX";
        const char* created=mkdtemp(pattern);
        require(created!=nullptr,"cannot create private control-test directory");
        path=created;
        require(chdir(path.c_str())==0,"cannot enter private control-test directory");
    }
    ~PrivateWork() {
        if(previous>=0) {
            const int restored=fchdir(previous);
            const int closed=close(previous);
            if(restored<0 || closed<0)cleanup_failed=true;
        }
        std::error_code error;
        std::filesystem::remove_all(path,error);
        if(error)cleanup_failed=true;
    }
};

void create_marker(const std::filesystem::path& path) {
    const int file=open(path.c_str(),O_WRONLY|O_CREAT|O_EXCL|O_CLOEXEC,0600);
    require(file>=0,"cannot create the test stop marker");
    require(fchmod(file,0600)==0,"cannot set the test stop marker mode");
    require(close(file)==0,"cannot close the test stop marker");
}

void stop_files() {
    PrivateWork work;
    const auto marker=work.path/".gpu-stop";
    wb_capture::StopFile stop(marker.string());
    require(!stop.requested(),"absent stop marker requested a stop");
    create_marker(marker);
    require(stop.requested(),"valid private stop marker was ignored");
    require(chmod(marker.c_str(),0644)==0,"cannot change the test marker mode");
    refuses([&]{stop.requested();},"nonprivate stop marker was accepted");
    std::filesystem::remove(marker);
    create_marker(work.path/"retained");
    std::filesystem::create_symlink("retained",marker);
    refuses([&]{stop.requested();},"symlink stop marker was followed");
    require(std::filesystem::is_regular_file(work.path/"retained"),"symlink target was changed");
    std::filesystem::remove(marker);
    std::filesystem::create_directory(marker);
    refuses([&]{stop.requested();},"directory stop marker was accepted");
    std::filesystem::remove(marker);
    require(mkfifo(marker.c_str(),0600)==0,"cannot create the FIFO stop-marker test");
    refuses([&]{stop.requested();},"FIFO stop marker was accepted");
    std::filesystem::remove(marker);
    refuses([]{wb_capture::StopFile invalid(".gpu-stop");},"relative stop path was accepted");
    refuses([&]{wb_capture::StopFile invalid((work.path.parent_path()/"other-stop").string());},"stop path outside WORK was accepted");
    require(chmod(work.path.c_str(),0755)==0,"cannot change test WORK mode");
    refuses([&]{wb_capture::StopFile invalid(marker.string());},"nonprivate WORK was accepted");
    refuses([&]{stop.requested();},"changed WORK privacy was ignored");
    require(chmod(work.path.c_str(),0700)==0,"cannot restore test WORK mode");

    struct stat metadata{};
    metadata.st_mode=S_IFREG|0600;metadata.st_uid=getuid();
    require(wb_capture::stop_file_metadata(metadata,getuid()),"regular owner metadata was refused");
    require(!wb_capture::stop_file_metadata(metadata,getuid()+1),"foreign owner metadata was accepted");
    metadata.st_mode=S_IFDIR|0700;
    require(wb_capture::private_work_metadata(metadata,getuid()),"private WORK metadata was refused");
    require(!wb_capture::private_work_metadata(metadata,getuid()+1),"foreign WORK metadata was accepted");

    const auto child=work.path/"child";
    require(mkdir(child.c_str(),0700)==0 && chdir(child.c_str())==0,"cannot enter owned child directory");
    create_marker(child/".gpu-stop");
    require(!stop.requested(),"stop descriptor followed a later working-directory change");
    create_marker(marker);
    require(stop.requested(),"anchored original WORK marker was not observed");
}
} // namespace

int main() {
    try {
        modes();frame_indices();frame_timing();stop_files();
        require(!cleanup_failed,"private control-test cleanup failed");
        std::puts("Capture controls PASS: modes, stop-file custody, sequence and NVENC index limits");
        return 0;
    } catch(const std::exception& error) {
        std::fprintf(stderr,"Capture controls failed: %s\n",error.what());
        return 1;
    }
}
