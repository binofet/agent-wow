#pragma once

#include <d3d9.h>
#include <vulkan/vulkan_core.h>

// Scoped declarations adapted from DXVK's src/d3d9/d3d9_interfaces.h at
// 2af99a7fe0e0e6370e5ebaa267459ba4fc639751. The device vtable prefix ends at
// ReleaseSubmissionQueue. See LICENSE-DXVK for the upstream license notice.
struct ID3D9VkInteropTexture : IUnknown {
    virtual HRESULT STDMETHODCALLTYPE GetVulkanImageInfo(
        VkImage* handle, VkImageLayout* layout, VkImageCreateInfo* info) = 0;
};

struct ID3D9VkInteropDevice : IUnknown {
    virtual void STDMETHODCALLTYPE GetVulkanHandles(
        VkInstance* instance, VkPhysicalDevice* physicalDevice, VkDevice* device) = 0;
    virtual void STDMETHODCALLTYPE GetSubmissionQueue(
        VkQueue* queue, uint32_t* queueIndex, uint32_t* queueFamilyIndex) = 0;
    virtual void STDMETHODCALLTYPE TransitionTextureLayout(
        ID3D9VkInteropTexture* texture, const VkImageSubresourceRange* subresources,
        VkImageLayout oldLayout, VkImageLayout newLayout) = 0;
    virtual void STDMETHODCALLTYPE FlushRenderingCommands() = 0;
    virtual void STDMETHODCALLTYPE LockSubmissionQueue() = 0;
    virtual void STDMETHODCALLTYPE ReleaseSubmissionQueue() = 0;
};

inline constexpr GUID interopTextureIID = {
    0xd56344f5, 0x8d35, 0x46fd, {0x80, 0x6d, 0x94, 0xc3, 0x51, 0xb4, 0x72, 0xc1},
};
inline constexpr GUID interopDeviceIID = {
    0x2eaa4b89, 0x0107, 0x4bdb, {0x87, 0xf7, 0x0f, 0x54, 0x1c, 0x49, 0x3c, 0xe0},
};
