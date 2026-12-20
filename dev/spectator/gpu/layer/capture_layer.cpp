// Private bounded prototype: DXVK's flushed back buffer -> device-only buffer -> NVENC.
// Vulkan loader layer interface follows Khronos vk_layer.h. No presentation or readback.
#include <vulkan/vulkan.h>
#include <vulkan/vk_layer.h>
#include "../interop/host_encoder.h"
#include "../frame_timing.h"
#include "capture_control.h"

#include <algorithm>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <memory>
#include <mutex>
#include <stdexcept>
#include <string>
#include <unordered_map>
#include <vector>
#include <unistd.h>

namespace {
using Clock = std::chrono::steady_clock;
constexpr char Marker[] = "WB_OFFSCREEN_FRAME_V1:";
constexpr char TimedMarker[] = "WB_OFFSCREEN_FRAME_V2:";
static_assert(sizeof(Marker)==sizeof(TimedMarker));
constexpr char LayerName[] = "VK_LAYER_WB_gpu_capture";
using wb_capture::capture_options;
void check(VkResult value, const char* operation) {
    if (value != VK_SUCCESS) throw std::runtime_error(std::string(operation)+": "+std::to_string(value));
}
template<class T> void* key(T object) { return *reinterpret_cast<void**>(object); }
struct Instance {
    VkInstance instance{};
    PFN_vkGetInstanceProcAddr gipa{};
    template<class T> T get(const char* name) const {
        auto result = reinterpret_cast<T>(gipa(instance,name));
        if (!result) throw std::runtime_error(std::string("missing instance entry ")+name);
        return result;
    }
};
struct Device;
struct Capture {
    Device& owner;
    VkBuffer buffer{};
    VkDeviceMemory memory{};
    VkSemaphore ready{}, returned{};
    VkCommandPool pool{};
    VkCommandBuffer commands{};
    VkFence fence{};
    WbHostEncoder* encoder{};
    std::unique_ptr<wb_capture::StopFile> stop_file;
    VkDeviceSize allocation_size{};
    uint32_t width{},height{};
    VkFormat format{};
    uint64_t count{};
    bool submitted=false;
    Clock::time_point start;
    std::chrono::system_clock::time_point wall_before,wall_after;
    explicit Capture(Device& d):owner(d) {
        wall_before=std::chrono::system_clock::now();
        start=Clock::now();
        wall_after=std::chrono::system_clock::now();
    }
    ~Capture();
    void initialize(uint32_t w,uint32_t h,VkFormat f);
    bool frame(VkImage image,VkImageLayout layout,uint64_t sequence,
               Clock::time_point received,const wb_capture::PresentTiming& timing);
    void finish();
};
struct Device {
    VkDevice device{};
    VkPhysicalDevice physical{};
    std::shared_ptr<Instance> instance;
    PFN_vkGetDeviceProcAddr gdpa{};
    VkQueue queue{};
    uint32_t family{};
    PFN_vkSetDeviceLoaderData set_loader_data{};
    std::unordered_map<VkImage,VkImageCreateInfo> images;
    std::mutex mutex;
    std::unique_ptr<Capture> capture;
    bool complete=false,failed=false;
    template<class T> T get(const char* name) const {
        auto result=reinterpret_cast<T>(gdpa(device,name));
        if(!result) throw std::runtime_error(std::string("missing device entry ")+name);
        return result;
    }
};
std::mutex states_mutex;
std::unordered_map<void*,std::shared_ptr<Instance>> instances;
std::unordered_map<void*,std::shared_ptr<Device>> devices;
std::shared_ptr<Instance> instance_for(VkInstance instance) {
    std::lock_guard guard(states_mutex);
    auto it=instances.find(key(instance));
    return it==instances.end()?nullptr:it->second;
}
std::shared_ptr<Instance> instance_for_physical(VkPhysicalDevice physical) {
    std::lock_guard guard(states_mutex);
    auto it=instances.find(key(physical));
    return it==instances.end()?nullptr:it->second;
}
std::shared_ptr<Device> device_for(VkDevice device) {
    std::lock_guard guard(states_mutex);
    auto it=devices.find(key(device));
    return it==devices.end()?nullptr:it->second;
}
struct Fd {
    int value=-1;
    ~Fd(){if(value>=0)close(value);}
    int release(){auto fd=value;value=-1;return fd;}
};

Capture::~Capture() {
    // Caller has already stopped issuing frames; do not touch other devices/queues.
    auto& d=owner;
    if(submitted) {
        auto wait=reinterpret_cast<PFN_vkQueueWaitIdle>(d.gdpa(d.device,"vkQueueWaitIdle"));
        if(wait && wait(d.queue)!=VK_SUCCESS)std::fprintf(stderr,"WB GPU owned queue wait failed during cleanup\n");
    }
    char error[512]{};
    if(encoder && wb_host_encoder_close(encoder,error,sizeof(error))!=WB_HOST_ENCODER_OK)
        std::fprintf(stderr,"WB GPU close error: %s\n",error);
#define CLEAN(type,entry,object) if(object) { auto fn=reinterpret_cast<type>(d.gdpa(d.device,entry)); if(fn)fn(d.device,object,nullptr); }
    CLEAN(PFN_vkDestroyFence,"vkDestroyFence",fence);
    CLEAN(PFN_vkDestroyCommandPool,"vkDestroyCommandPool",pool);
    CLEAN(PFN_vkDestroySemaphore,"vkDestroySemaphore",returned);
    CLEAN(PFN_vkDestroySemaphore,"vkDestroySemaphore",ready);
    CLEAN(PFN_vkDestroyBuffer,"vkDestroyBuffer",buffer);
    CLEAN(PFN_vkFreeMemory,"vkFreeMemory",memory);
#undef CLEAN
}

void Capture::initialize(uint32_t w,uint32_t h,VkFormat f) {
    const auto options=capture_options(); // Reject invalid settings before GPU allocation.
    if(!options.stop_file.empty()) {
        stop_file=std::make_unique<wb_capture::StopFile>(options.stop_file);
        stop_file->requested(); // Validate an existing marker before allocating capture resources.
    }
    if(!w||!h||w>4096||h>4096)throw std::runtime_error("unsupported capture dimensions");
    if(f!=VK_FORMAT_R8G8B8A8_UNORM && f!=VK_FORMAT_R8G8B8A8_SRGB &&
       f!=VK_FORMAT_B8G8R8A8_UNORM && f!=VK_FORMAT_B8G8R8A8_SRGB)
        throw std::runtime_error("unsupported back buffer format");
    width=w;height=h;format=f;
    auto& d=owner;
    VkExternalMemoryBufferCreateInfo external{VK_STRUCTURE_TYPE_EXTERNAL_MEMORY_BUFFER_CREATE_INFO};
    external.handleTypes=VK_EXTERNAL_MEMORY_HANDLE_TYPE_OPAQUE_FD_BIT;
    VkBufferCreateInfo info{VK_STRUCTURE_TYPE_BUFFER_CREATE_INFO};
    info.pNext=&external;
    info.size=VkDeviceSize(width)*height*4;
    info.usage=VK_BUFFER_USAGE_TRANSFER_DST_BIT;
    check(d.get<PFN_vkCreateBuffer>("vkCreateBuffer")(d.device,&info,nullptr,&buffer),"create export buffer");
    VkMemoryRequirements requirements{};
    d.get<PFN_vkGetBufferMemoryRequirements>("vkGetBufferMemoryRequirements")(d.device,buffer,&requirements);
    VkPhysicalDeviceMemoryProperties properties{};
    d.instance->get<PFN_vkGetPhysicalDeviceMemoryProperties>("vkGetPhysicalDeviceMemoryProperties")(d.physical,&properties);
    uint32_t type=properties.memoryTypeCount;
    for(uint32_t i=0;i<properties.memoryTypeCount;++i) {
        auto flags=properties.memoryTypes[i].propertyFlags;
        if((requirements.memoryTypeBits&(1u<<i)) && (flags&VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT) &&
           !(flags&VK_MEMORY_PROPERTY_HOST_VISIBLE_BIT)){type=i;break;}
    }
    if(type==properties.memoryTypeCount)throw std::runtime_error("no device-only buffer memory");
    VkExportMemoryAllocateInfo export_info{VK_STRUCTURE_TYPE_EXPORT_MEMORY_ALLOCATE_INFO};
    export_info.handleTypes=VK_EXTERNAL_MEMORY_HANDLE_TYPE_OPAQUE_FD_BIT;
    VkMemoryDedicatedAllocateInfo dedicated{VK_STRUCTURE_TYPE_MEMORY_DEDICATED_ALLOCATE_INFO};
    dedicated.pNext=&export_info;dedicated.buffer=buffer;
    VkMemoryAllocateInfo allocation{VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO};
    allocation.pNext=&dedicated;allocation.allocationSize=requirements.size;allocation.memoryTypeIndex=type;
    allocation_size=requirements.size;
    check(d.get<PFN_vkAllocateMemory>("vkAllocateMemory")(d.device,&allocation,nullptr,&memory),"allocate device-only export memory");
    check(d.get<PFN_vkBindBufferMemory>("vkBindBufferMemory")(d.device,buffer,memory,0),"bind export memory");
    VkExportSemaphoreCreateInfo sem_external{VK_STRUCTURE_TYPE_EXPORT_SEMAPHORE_CREATE_INFO};
    sem_external.handleTypes=VK_EXTERNAL_SEMAPHORE_HANDLE_TYPE_OPAQUE_FD_BIT;
    VkSemaphoreCreateInfo sem{VK_STRUCTURE_TYPE_SEMAPHORE_CREATE_INFO};sem.pNext=&sem_external;
    auto create_sem=d.get<PFN_vkCreateSemaphore>("vkCreateSemaphore");
    check(create_sem(d.device,&sem,nullptr,&ready),"create ready semaphore");
    check(create_sem(d.device,&sem,nullptr,&returned),"create returned semaphore");
    VkCommandPoolCreateInfo pool_info{VK_STRUCTURE_TYPE_COMMAND_POOL_CREATE_INFO};
    pool_info.flags=VK_COMMAND_POOL_CREATE_RESET_COMMAND_BUFFER_BIT;pool_info.queueFamilyIndex=d.family;
    check(d.get<PFN_vkCreateCommandPool>("vkCreateCommandPool")(d.device,&pool_info,nullptr,&pool),"create capture pool");
    VkCommandBufferAllocateInfo commands_info{VK_STRUCTURE_TYPE_COMMAND_BUFFER_ALLOCATE_INFO};
    commands_info.commandPool=pool;commands_info.level=VK_COMMAND_BUFFER_LEVEL_PRIMARY;commands_info.commandBufferCount=1;
    check(d.get<PFN_vkAllocateCommandBuffers>("vkAllocateCommandBuffers")(d.device,&commands_info,&commands),"allocate capture commands");
    if(!d.set_loader_data)throw std::runtime_error("loader did not supply dispatch initializer");
    check(d.set_loader_data(d.device,commands),"set capture command loader data");
    VkFenceCreateInfo fence_info{VK_STRUCTURE_TYPE_FENCE_CREATE_INFO};
    fence_info.flags=VK_FENCE_CREATE_SIGNALED_BIT;
    check(d.get<PFN_vkCreateFence>("vkCreateFence")(d.device,&fence_info,nullptr,&fence),"create capture fence");
    Fd memory_fd,ready_fd,returned_fd;
    VkMemoryGetFdInfoKHR memory_export{VK_STRUCTURE_TYPE_MEMORY_GET_FD_INFO_KHR};
    memory_export.memory=memory;memory_export.handleType=VK_EXTERNAL_MEMORY_HANDLE_TYPE_OPAQUE_FD_BIT;
    check(d.get<PFN_vkGetMemoryFdKHR>("vkGetMemoryFdKHR")(d.device,&memory_export,&memory_fd.value),"export buffer FD");
    VkSemaphoreGetFdInfoKHR semaphore_export{VK_STRUCTURE_TYPE_SEMAPHORE_GET_FD_INFO_KHR};
    semaphore_export.handleType=VK_EXTERNAL_SEMAPHORE_HANDLE_TYPE_OPAQUE_FD_BIT;
    auto export_sem=d.get<PFN_vkGetSemaphoreFdKHR>("vkGetSemaphoreFdKHR");
    semaphore_export.semaphore=ready;check(export_sem(d.device,&semaphore_export,&ready_fd.value),"export ready FD");
    semaphore_export.semaphore=returned;check(export_sem(d.device,&semaphore_export,&returned_fd.value),"export returned FD");
    const char* output=std::getenv("WB_GPU_CAPTURE_OUTPUT");
    if(!output||!*output)throw std::runtime_error("WB_GPU_CAPTURE_OUTPUT required");
    WbHostEncoderInfo consumer{};
    consumer.physical_device=d.physical;
    consumer.get_physical_device_properties2=d.instance->get<PFN_vkGetPhysicalDeviceProperties2>("vkGetPhysicalDeviceProperties2");
    consumer.allocation_size=allocation_size;consumer.width=width;consumer.height=height;consumer.pitch=width*4;
    consumer.fps=30;consumer.format=format;consumer.output_path=output;
    consumer.output_format=options.format;consumer.frame_limit=options.frame_limit;
    consumer.capture_mode=options.mode;
    consumer.memory_fd=memory_fd.release();consumer.ready_fd=ready_fd.release();consumer.returned_fd=returned_fd.release();
    char error[512]{};
    if(wb_host_encoder_open(&consumer,&encoder,error,sizeof(error))!=WB_HOST_ENCODER_OK)
        throw std::runtime_error(std::string("open NVENC consumer: ")+error);
    std::fprintf(stderr,"WB GPU capture initialized native_bits=%zu size=%ux%u format=%d device_only_bytes=%llu no_wsi=1 container=%s frame_limit=%u pid=%ld origin_monotonic_us=%lld origin_wall_before_us=%lld origin_wall_after_us=%lld capture_mode=%s\n",
        sizeof(void*)*8,width,height,int(format),static_cast<unsigned long long>(allocation_size),
        options.format==WB_HOST_ENCODER_MATROSKA?"matroska":"raw_h264",options.frame_limit,long(getpid()),
        static_cast<long long>(std::chrono::duration_cast<std::chrono::microseconds>(start.time_since_epoch()).count()),
        static_cast<long long>(std::chrono::duration_cast<std::chrono::microseconds>(wall_before.time_since_epoch()).count()),
        static_cast<long long>(std::chrono::duration_cast<std::chrono::microseconds>(wall_after.time_since_epoch()).count()),
        options.mode==WB_HOST_ENCODER_UNLIMITED?"unlimited":"bounded");
}

bool Capture::frame(VkImage image,VkImageLayout layout,uint64_t sequence,
                    Clock::time_point received,const wb_capture::PresentTiming& timing) {
    auto& d=owner;
    if(sequence!=count+1)throw std::runtime_error("nonconsecutive frame marker");
    const auto wait=d.get<PFN_vkWaitForFences>("vkWaitForFences");
    const auto before_fence=Clock::now();
    check(wait(d.device,1,&fence,VK_TRUE,5'000'000'000ull),"wait prior capture fence");
    const auto after_fence=Clock::now();
    check(d.get<PFN_vkResetFences>("vkResetFences")(d.device,1,&fence),"reset capture fence");
    check(d.get<PFN_vkResetCommandBuffer>("vkResetCommandBuffer")(commands,0),"reset capture commands");
    VkCommandBufferBeginInfo begin{VK_STRUCTURE_TYPE_COMMAND_BUFFER_BEGIN_INFO};
    begin.flags=VK_COMMAND_BUFFER_USAGE_ONE_TIME_SUBMIT_BIT;
    check(d.get<PFN_vkBeginCommandBuffer>("vkBeginCommandBuffer")(commands,&begin),"begin capture");
    auto barrier=d.get<PFN_vkCmdPipelineBarrier>("vkCmdPipelineBarrier");
    VkBufferMemoryBarrier ownership{VK_STRUCTURE_TYPE_BUFFER_MEMORY_BARRIER};
    ownership.buffer=buffer;ownership.offset=0;ownership.size=VK_WHOLE_SIZE;
    if(count) {
        ownership.srcQueueFamilyIndex=VK_QUEUE_FAMILY_EXTERNAL;ownership.dstQueueFamilyIndex=d.family;
        ownership.dstAccessMask=VK_ACCESS_TRANSFER_WRITE_BIT;
        barrier(commands,VK_PIPELINE_STAGE_TOP_OF_PIPE_BIT,VK_PIPELINE_STAGE_TRANSFER_BIT,0,0,nullptr,1,&ownership,0,nullptr);
    }
    VkImageMemoryBarrier image_barrier{VK_STRUCTURE_TYPE_IMAGE_MEMORY_BARRIER};
    image_barrier.image=image;image_barrier.subresourceRange={VK_IMAGE_ASPECT_COLOR_BIT,0,1,0,1};
    image_barrier.srcQueueFamilyIndex=image_barrier.dstQueueFamilyIndex=VK_QUEUE_FAMILY_IGNORED;
    image_barrier.oldLayout=layout;image_barrier.newLayout=VK_IMAGE_LAYOUT_TRANSFER_SRC_OPTIMAL;
    image_barrier.srcAccessMask=VK_ACCESS_MEMORY_WRITE_BIT;image_barrier.dstAccessMask=VK_ACCESS_TRANSFER_READ_BIT;
    barrier(commands,VK_PIPELINE_STAGE_ALL_COMMANDS_BIT,VK_PIPELINE_STAGE_TRANSFER_BIT,0,0,nullptr,0,nullptr,1,&image_barrier);
    VkBufferImageCopy copy{};copy.imageSubresource={VK_IMAGE_ASPECT_COLOR_BIT,0,0,1};copy.imageExtent={width,height,1};
    d.get<PFN_vkCmdCopyImageToBuffer>("vkCmdCopyImageToBuffer")(commands,image,VK_IMAGE_LAYOUT_TRANSFER_SRC_OPTIMAL,buffer,1,&copy);
    image_barrier.oldLayout=VK_IMAGE_LAYOUT_TRANSFER_SRC_OPTIMAL;image_barrier.newLayout=layout;
    image_barrier.srcAccessMask=VK_ACCESS_TRANSFER_READ_BIT;
    image_barrier.dstAccessMask=VK_ACCESS_MEMORY_READ_BIT|VK_ACCESS_MEMORY_WRITE_BIT;
    barrier(commands,VK_PIPELINE_STAGE_TRANSFER_BIT,VK_PIPELINE_STAGE_ALL_COMMANDS_BIT,0,0,nullptr,0,nullptr,1,&image_barrier);
    ownership.srcQueueFamilyIndex=d.family;ownership.dstQueueFamilyIndex=VK_QUEUE_FAMILY_EXTERNAL;
    ownership.srcAccessMask=VK_ACCESS_TRANSFER_WRITE_BIT;ownership.dstAccessMask=0;
    barrier(commands,VK_PIPELINE_STAGE_TRANSFER_BIT,VK_PIPELINE_STAGE_BOTTOM_OF_PIPE_BIT,0,0,nullptr,1,&ownership,0,nullptr);
    check(d.get<PFN_vkEndCommandBuffer>("vkEndCommandBuffer")(commands),"end capture");
    VkPipelineStageFlags wait_at=VK_PIPELINE_STAGE_ALL_COMMANDS_BIT;
    VkSubmitInfo submit{VK_STRUCTURE_TYPE_SUBMIT_INFO};
    submit.waitSemaphoreCount=count?1:0;submit.pWaitSemaphores=&returned;submit.pWaitDstStageMask=&wait_at;
    submit.commandBufferCount=1;submit.pCommandBuffers=&commands;submit.signalSemaphoreCount=1;submit.pSignalSemaphores=&ready;
    auto now=Clock::now();
    uint64_t timestamp=std::chrono::duration_cast<std::chrono::microseconds>(now-start).count();
    check(d.get<PFN_vkQueueSubmit>("vkQueueSubmit")(d.queue,1,&submit,fence),"submit back buffer capture");
    submitted=true;
    char error[512]{};
    auto result=wb_host_encoder_encode(encoder,sequence,timestamp,error,sizeof(error));
    if(result==WB_HOST_ENCODER_ERROR)throw std::runtime_error(std::string("encode back buffer: ")+error);
    ++count;
    // Keep the frame ledger byte-compatible. Stage observations are numeric
    // only, emitted in the same write, outside the submit-to-write interval.
    const auto written=Clock::now();
    auto us=[](Clock::duration dt) -> long long {
        return std::chrono::duration_cast<std::chrono::microseconds>(dt).count();
    };
    std::fprintf(stderr,"WB_GPU_FRAME sequence=%llu monotonic_us=%llu submit_to_write_ms=%.3f\n"
        "WB_GPU_TIMING sequence=%llu present_interval_us=%lld game_us=%lld previous_present_us=%lld "
        "lock_us=%lld pace_us=%lld flush_us=%lld queue_us=%lld layer_us=%lld fence_us=%lld commands_us=%lld\n",
        static_cast<unsigned long long>(sequence),static_cast<unsigned long long>(timestamp),
        std::chrono::duration<double,std::milli>(written-now).count(),
        static_cast<unsigned long long>(sequence),timing.interval,timing.game,timing.native,timing.lock,
        timing.pace,timing.flush,timing.queue,us(before_fence-received),us(after_fence-before_fence),us(now-after_fence));
    return result==WB_HOST_ENCODER_COMPLETE;
}

void Capture::finish() {
    check(owner.get<PFN_vkQueueWaitIdle>("vkQueueWaitIdle")(owner.queue),"await final owned GPU copy");
    submitted=false;
    auto consumer=encoder;
    encoder=nullptr; // close consumes the handle, including on failure.
    char error[512]{};
    if(wb_host_encoder_close(consumer,error,sizeof(error))!=WB_HOST_ENCODER_OK)
        throw std::runtime_error(std::string("finalize compressed capture: ")+error);
}
} // namespace

extern "C" {
VKAPI_ATTR PFN_vkVoidFunction VKAPI_CALL vkGetInstanceProcAddr(VkInstance,const char*);
VKAPI_ATTR PFN_vkVoidFunction VKAPI_CALL vkGetDeviceProcAddr(VkDevice,const char*);

VKAPI_ATTR VkResult VKAPI_CALL vkCreateInstance(const VkInstanceCreateInfo* info,const VkAllocationCallbacks* allocator,VkInstance* output) {
    auto chain=reinterpret_cast<VkLayerInstanceCreateInfo*>(const_cast<void*>(info->pNext));
    while(chain && !(chain->sType==VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO && chain->function==VK_LAYER_LINK_INFO))
        chain=reinterpret_cast<VkLayerInstanceCreateInfo*>(const_cast<void*>(chain->pNext));
    if(!chain||!chain->u.pLayerInfo)return VK_ERROR_INITIALIZATION_FAILED;
    auto next=chain->u.pLayerInfo->pfnNextGetInstanceProcAddr;
    auto create=reinterpret_cast<PFN_vkCreateInstance>(next(VK_NULL_HANDLE,"vkCreateInstance"));
    chain->u.pLayerInfo=chain->u.pLayerInfo->pNext;
    auto result=create(info,allocator,output);
    if(result!=VK_SUCCESS)return result;
    auto state=std::make_shared<Instance>();state->instance=*output;state->gipa=next;
    {std::lock_guard lock(states_mutex);instances[key(*output)]=state;}
    std::fprintf(stderr,"WB GPU Vulkan layer active; surface/swapchain/presentation calls are refused\n");
    return VK_SUCCESS;
}

VKAPI_ATTR void VKAPI_CALL vkDestroyInstance(VkInstance instance,const VkAllocationCallbacks* allocator) {
    auto state=instance_for(instance);if(!state)return;
    {std::lock_guard lock(states_mutex);instances.erase(key(instance));}
    state->get<PFN_vkDestroyInstance>("vkDestroyInstance")(instance,allocator);
}

VKAPI_ATTR VkResult VKAPI_CALL vkCreateDevice(VkPhysicalDevice physical,const VkDeviceCreateInfo* info,
                                            const VkAllocationCallbacks* allocator,VkDevice* output) {
    auto state=instance_for_physical(physical);if(!state)return VK_ERROR_INITIALIZATION_FAILED;
    VkDevice created{};
    PFN_vkDestroyDevice destroy_created{};
    // The Vulkan loader seeds this slot for the next layer's CreateDevice.
    // Preserve that value until the chain has actually created a device.
    try {
        auto chain=reinterpret_cast<VkLayerDeviceCreateInfo*>(const_cast<void*>(info->pNext));
        PFN_vkSetDeviceLoaderData loader_data=nullptr;
        for(auto link=chain;link;link=reinterpret_cast<VkLayerDeviceCreateInfo*>(const_cast<void*>(link->pNext)))
            if(link->sType==VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO && link->function==VK_LOADER_DATA_CALLBACK)
                loader_data=link->u.pfnSetDeviceLoaderData;
        while(chain && !(chain->sType==VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO && chain->function==VK_LAYER_LINK_INFO))
            chain=reinterpret_cast<VkLayerDeviceCreateInfo*>(const_cast<void*>(chain->pNext));
        if(!chain||!chain->u.pLayerInfo)return VK_ERROR_INITIALIZATION_FAILED;
        auto next_gipa=chain->u.pLayerInfo->pfnNextGetInstanceProcAddr;
        auto next_gdpa=chain->u.pLayerInfo->pfnNextGetDeviceProcAddr;
        auto create=reinterpret_cast<PFN_vkCreateDevice>(next_gipa(state->instance,"vkCreateDevice"));
        uint32_t count=0;
        auto enumerate=state->get<PFN_vkEnumerateDeviceExtensionProperties>("vkEnumerateDeviceExtensionProperties");
        check(enumerate(physical,nullptr,&count,nullptr),"enumerate capture extensions");
        std::vector<VkExtensionProperties> available(count);
        check(enumerate(physical,nullptr,&count,available.data()),"read capture extensions");
        std::vector<const char*> extensions;
        for(uint32_t i=0;i<info->enabledExtensionCount;++i)extensions.push_back(info->ppEnabledExtensionNames[i]);
        for(auto required:{VK_KHR_EXTERNAL_MEMORY_FD_EXTENSION_NAME,VK_KHR_EXTERNAL_SEMAPHORE_FD_EXTENSION_NAME,VK_EXT_PCI_BUS_INFO_EXTENSION_NAME}){
            if(std::none_of(available.begin(),available.end(),[&](auto& x){return !std::strcmp(x.extensionName,required);}))
                throw std::runtime_error(std::string("missing capture device extension ")+required);
            if(std::none_of(extensions.begin(),extensions.end(),[&](auto x){return !std::strcmp(x,required);}))extensions.push_back(required);
        }
        uint32_t families=0;
        auto get_families=state->get<PFN_vkGetPhysicalDeviceQueueFamilyProperties>("vkGetPhysicalDeviceQueueFamilyProperties");
        get_families(physical,&families,nullptr);std::vector<VkQueueFamilyProperties> properties(families);
        get_families(physical,&families,properties.data());
        uint32_t family=families;
        for(uint32_t i=0;i<info->queueCreateInfoCount;++i){auto& q=info->pQueueCreateInfos[i];
            if(q.queueFamilyIndex<families && q.queueCount && !q.flags && (properties[q.queueFamilyIndex].queueFlags&VK_QUEUE_GRAPHICS_BIT)){
                family=q.queueFamilyIndex;break;
            }
        }
        if(family==families)throw std::runtime_error("no requested ordinary graphics queue");
        VkDeviceCreateInfo modified=*info;modified.enabledExtensionCount=extensions.size();modified.ppEnabledExtensionNames=extensions.data();
        chain->u.pLayerInfo=chain->u.pLayerInfo->pNext;
        if(!loader_data)throw std::runtime_error("loader did not supply queue dispatch initializer");
        auto result=create(physical,&modified,allocator,output);if(result!=VK_SUCCESS)return result;
        created=*output;
        destroy_created=reinterpret_cast<PFN_vkDestroyDevice>(next_gdpa(created,"vkDestroyDevice"));
        auto d=std::make_shared<Device>();d->device=*output;d->physical=physical;d->instance=state;d->gdpa=next_gdpa;
        d->family=family;d->set_loader_data=loader_data;
        d->get<PFN_vkGetDeviceQueue>("vkGetDeviceQueue")(*output,family,0,&d->queue);
        check(loader_data(*output,d->queue),"set capture queue loader data");
        {std::lock_guard lock(states_mutex);devices[key(*output)]=d;}
        created=VK_NULL_HANDLE;
        return VK_SUCCESS;
    } catch(const std::exception& error){
        if(created) {
            if(destroy_created)destroy_created(created,allocator);
            *output=VK_NULL_HANDLE;
        }
        std::fprintf(stderr,"WB GPU device error: %s\n",error.what());return VK_ERROR_INITIALIZATION_FAILED;
    }
}

VKAPI_ATTR void VKAPI_CALL vkDestroyDevice(VkDevice device,const VkAllocationCallbacks* allocator) {
    auto d=device_for(device);if(!d)return;
    {std::lock_guard lock(d->mutex);d->capture.reset();}
    {std::lock_guard lock(states_mutex);devices.erase(key(device));}
    d->get<PFN_vkDestroyDevice>("vkDestroyDevice")(device,allocator);
}

VKAPI_ATTR VkResult VKAPI_CALL vkCreateImage(VkDevice device,const VkImageCreateInfo* info,const VkAllocationCallbacks* allocator,VkImage* image) {
    auto d=device_for(device);if(!d)return VK_ERROR_INITIALIZATION_FAILED;
    auto result=d->get<PFN_vkCreateImage>("vkCreateImage")(device,info,allocator,image);
    if(result==VK_SUCCESS){std::lock_guard lock(d->mutex);d->images[*image]=*info;}
    return result;
}
VKAPI_ATTR void VKAPI_CALL vkDestroyImage(VkDevice device,VkImage image,const VkAllocationCallbacks* allocator) {
    auto d=device_for(device);if(!d)return;
    {std::lock_guard lock(d->mutex);d->images.erase(image);}
    d->get<PFN_vkDestroyImage>("vkDestroyImage")(device,image,allocator);
}
VKAPI_ATTR VkResult VKAPI_CALL vkSetDebugUtilsObjectNameEXT(VkDevice device,const VkDebugUtilsObjectNameInfoEXT* name) {
    const bool timed=name && name->pObjectName && !std::strncmp(name->pObjectName,TimedMarker,sizeof(TimedMarker)-1);
    const bool frame=timed || (name && name->pObjectName && !std::strncmp(name->pObjectName,Marker,sizeof(Marker)-1));
    const auto received=frame?Clock::now():Clock::time_point{};
    auto d=device_for(device);if(!d)return VK_ERROR_INITIALIZATION_FAILED;
    if(!frame) {
        auto next=reinterpret_cast<PFN_vkSetDebugUtilsObjectNameEXT>(d->gdpa(device,"vkSetDebugUtilsObjectNameEXT"));
        return next?next(device,name):VK_SUCCESS;
    }
    std::lock_guard lock(d->mutex);
    if(d->failed)return VK_ERROR_DEVICE_LOST;
    if(d->complete)return VK_SUCCESS;
    try {
        unsigned width=0,height=0,format=0,layout=0,family=0,index=0;unsigned long long sequence=0;int end=0;
        wb_capture::PresentTiming timing;
        const char* fields=name->pObjectName+sizeof(Marker)-1;
        if(name->objectType!=VK_OBJECT_TYPE_IMAGE || std::sscanf(fields,"%u:%u:%u:%u:%llu:%u:%u%n",
            &width,&height,&format,&layout,&sequence,&family,&index,&end)!=7 ||
            (timed?!timing.parse(fields+end):fields[end]!='\0'))
            throw std::runtime_error("invalid frame marker");
        if(family!=d->family || index!=0)throw std::runtime_error("marker queue does not match the capture queue");
        auto image=reinterpret_cast<VkImage>(static_cast<uintptr_t>(name->objectHandle));
        auto found=d->images.find(image);
        if(found==d->images.end())throw std::runtime_error("marker image was not created on this native device");
        auto& actual=found->second;
        if(actual.imageType!=VK_IMAGE_TYPE_2D || actual.extent.width!=width || actual.extent.height!=height || actual.extent.depth!=1 ||
           actual.format!=VkFormat(format) || actual.samples!=VK_SAMPLE_COUNT_1_BIT || !(actual.usage&VK_IMAGE_USAGE_TRANSFER_SRC_BIT) ||
           actual.sharingMode!=VK_SHARING_MODE_EXCLUSIVE || actual.arrayLayers!=1 || actual.mipLevels!=1 ||
           layout==VK_IMAGE_LAYOUT_UNDEFINED || layout==VK_IMAGE_LAYOUT_PREINITIALIZED || layout==VK_IMAGE_LAYOUT_PRESENT_SRC_KHR)
            throw std::runtime_error("unsupported or inconsistent source image");
        if(!d->capture){d->capture=std::make_unique<Capture>(*d);d->capture->initialize(width,height,VkFormat(format));}
        const bool stop_requested=d->capture->stop_file && d->capture->stop_file->requested();
        if(stop_requested) {
            const auto frames=d->capture->count;
            d->capture->finish();
            d->capture.reset();
            d->complete=true;
            std::fprintf(stderr,"WB GPU capture complete reason=stop_requested frames=%llu output_closed=1 no_surface=1 no_present=1 no_raw_cpu_pixels=1\n",
                static_cast<unsigned long long>(frames));
            return VK_SUCCESS;
        }
        if(width!=d->capture->width || height!=d->capture->height || VkFormat(format)!=d->capture->format)
            throw std::runtime_error("back buffer resize not supported by bounded prototype");
        if(d->capture->frame(image,VkImageLayout(layout),sequence,received,timing)) {
            d->capture->finish();
            d->capture.reset();
            d->complete=true;
            std::fprintf(stderr,"WB GPU bounded capture complete frames=%llu output_closed=1 no_surface=1 no_present=1 no_raw_cpu_pixels=1\n",sequence);
        }
        return VK_SUCCESS;
    } catch(const std::exception& error){d->failed=true;std::fprintf(stderr,"WB GPU frame error: %s\n",error.what());return VK_ERROR_DEVICE_LOST;}
}
VKAPI_ATTR VkResult VKAPI_CALL forbidden_surface(VkInstance,const void*,const VkAllocationCallbacks*,VkSurfaceKHR*) {
    std::fprintf(stderr,"WB GPU forbidden presentation surface request\n");return VK_ERROR_FEATURE_NOT_PRESENT;
}
VKAPI_ATTR VkResult VKAPI_CALL vkCreateSwapchainKHR(VkDevice,const VkSwapchainCreateInfoKHR*,const VkAllocationCallbacks*,VkSwapchainKHR*) {
    std::fprintf(stderr,"WB GPU forbidden swapchain request\n");return VK_ERROR_FEATURE_NOT_PRESENT;
}
VKAPI_ATTR VkResult VKAPI_CALL vkQueuePresentKHR(VkQueue,const VkPresentInfoKHR*) {
    std::fprintf(stderr,"WB GPU forbidden queue presentation request\n");return VK_ERROR_FEATURE_NOT_PRESENT;
}

static PFN_vkVoidFunction intercept(const char* name) {
#define ENTRY(x) if(!std::strcmp(name,#x))return reinterpret_cast<PFN_vkVoidFunction>(x)
    ENTRY(vkGetInstanceProcAddr);ENTRY(vkGetDeviceProcAddr);ENTRY(vkCreateInstance);ENTRY(vkDestroyInstance);
    ENTRY(vkCreateDevice);ENTRY(vkDestroyDevice);ENTRY(vkCreateImage);ENTRY(vkDestroyImage);
    ENTRY(vkSetDebugUtilsObjectNameEXT);ENTRY(vkCreateSwapchainKHR);ENTRY(vkQueuePresentKHR);
#undef ENTRY
    for(auto surface:{"vkCreateXlibSurfaceKHR","vkCreateXcbSurfaceKHR","vkCreateWaylandSurfaceKHR","vkCreateHeadlessSurfaceEXT","vkCreateWin32SurfaceKHR"})
        if(!std::strcmp(name,surface))return reinterpret_cast<PFN_vkVoidFunction>(forbidden_surface);
    return nullptr;
}
VKAPI_ATTR PFN_vkVoidFunction VKAPI_CALL vkGetInstanceProcAddr(VkInstance instance,const char* name) {
    if(auto entry=intercept(name))return entry;
    if(!instance)return nullptr;
    auto state=instance_for(instance);return state?state->gipa(instance,name):nullptr;
}
VKAPI_ATTR PFN_vkVoidFunction VKAPI_CALL vkGetDeviceProcAddr(VkDevice device,const char* name) {
    if(auto entry=intercept(name))return entry;
    if(!device)return nullptr;
    auto state=device_for(device);return state?state->gdpa(device,name):nullptr;
}
VKAPI_ATTR VkResult VKAPI_CALL vkNegotiateLoaderLayerInterfaceVersion(VkNegotiateLayerInterface* version) {
    if(!version || version->sType!=LAYER_NEGOTIATE_INTERFACE_STRUCT)return VK_ERROR_INITIALIZATION_FAILED;
    version->loaderLayerInterfaceVersion=std::min(version->loaderLayerInterfaceVersion,2u);
    version->pfnGetInstanceProcAddr=vkGetInstanceProcAddr;
    version->pfnGetDeviceProcAddr=vkGetDeviceProcAddr;
    version->pfnGetPhysicalDeviceProcAddr=nullptr;
    return VK_SUCCESS;
}
}
