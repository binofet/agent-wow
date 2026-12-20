#include "../dxvk_d3d9_interop.hpp"
#include "../../frame_timing.h"

#include <atomic>
#include <bit>
#include <cstdio>
#include <cstring>
#include <cwchar>
#include <iterator>
#include <memory>
#include <type_traits>

namespace {

static_assert(sizeof(void*) == 4);
static_assert(std::is_same_v<VkImage, uint64_t>);

// Ordinary D3D9 COM slots from the SDK. The separate ABI check uses offsetof
// on the SDK's C vtables so a header/layout mismatch fails the build check.
constexpr unsigned createDeviceSlot = 16;
constexpr unsigned additionalSwapchainSlot = 13;
constexpr unsigned resetSlot = 16;
constexpr unsigned devicePresentSlot = 17;
constexpr unsigned swapchainPresentSlot = 3;
constexpr unsigned framesPerSecond = 30;

std::atomic<unsigned> diagnostics{};

HRESULT report(const char* operation, HRESULT result = D3DERR_NOTAVAILABLE) {
    if (diagnostics.fetch_add(1, std::memory_order_relaxed) < 24) {
        char message[160]{};
        std::snprintf(message, sizeof(message), "wb d3d9: %s (0x%08lx)\n", operation,
            static_cast<unsigned long>(result));
        OutputDebugStringA(message);
        std::fputs(message, stderr);
    }
    return result;
}

struct ReleaseCom {
    void operator()(IUnknown* value) const { value->Release(); }
};

template<typename T>
using ComPtr = std::unique_ptr<T, ReleaseCom>;

class WriteLock {
public:
    explicit WriteLock(SRWLOCK& lock) : lock_(lock) { AcquireSRWLockExclusive(&lock_); }
    ~WriteLock() { ReleaseSRWLockExclusive(&lock_); }
    WriteLock(const WriteLock&) = delete;
    WriteLock& operator=(const WriteLock&) = delete;
private:
    SRWLOCK& lock_;
};

class SubmissionLock {
public:
    explicit SubmissionLock(ID3D9VkInteropDevice& interop) : interop_(interop) {
        interop_.LockSubmissionQueue();
    }
    ~SubmissionLock() { interop_.ReleaseSubmissionQueue(); }
    SubmissionLock(const SubmissionLock&) = delete;
    SubmissionLock& operator=(const SubmissionLock&) = delete;
private:
    ID3D9VkInteropDevice& interop_;
};

INIT_ONCE backendOnce = INIT_ONCE_STATIC_INIT;
HMODULE backend = nullptr;
HMODULE backendUser32 = nullptr;
unsigned shimModuleAnchor;

void shimTrace(const char* message) {
    if (diagnostics.fetch_add(1, std::memory_order_relaxed) < 24) {
        OutputDebugStringA(message);
        std::fputs(message, stderr);
        std::fflush(stderr);
    }
}

HMODULE warmUpUserDriver() {
    shimTrace("wb d3d9: keyboard_warmup before system user32 load\n");
    const HMODULE user32 = LoadLibraryExW(L"user32.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32);
    if (!user32) {
        const DWORD error = GetLastError();
        report("keyboard warmup load system user32", error ? HRESULT_FROM_WIN32(error) : D3DERR_NOTAVAILABLE);
        SetLastError(error);
        return nullptr;
    }

    const auto getLayoutList = std::bit_cast<decltype(&GetKeyboardLayoutList)>(
        GetProcAddress(user32, "GetKeyboardLayoutList"));
    if (!getLayoutList) {
        const DWORD error = GetLastError();
        FreeLibrary(user32);
        report("keyboard warmup resolve GetKeyboardLayoutList", error ? HRESULT_FROM_WIN32(error) : D3DERR_NOTAVAILABLE);
        SetLastError(error);
        return nullptr;
    }

    // Complete Wine's public user-driver dispatch before starting DXVK's
    // Vulkan initialization. Zero layouts is a valid diagnostic result.
    shimTrace("wb d3d9: keyboard_warmup before GetKeyboardLayoutList count\n");
    SetLastError(ERROR_SUCCESS);
    const int count = getLayoutList(0, nullptr);
    const DWORD error = GetLastError();
    char message[160]{};
    std::snprintf(message, sizeof(message),
        "wb d3d9: keyboard_warmup completed count=%d win32_error=%lu\n", count, error);
    shimTrace(message);
    return user32;
}

BOOL CALLBACK openBackend(INIT_ONCE*, void*, void**) {
    HMODULE self = nullptr;
    const auto anchor = reinterpret_cast<LPCWSTR>(&shimModuleAnchor);
    if (!GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS
        | GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, anchor, &self))
        return FALSE;

    wchar_t path[32768];
    const DWORD length = GetModuleFileNameW(self, path, static_cast<DWORD>(std::size(path)));
    if (!length || length >= std::size(path))
        return FALSE;
    wchar_t* const basename = std::wcsrchr(path, L'\\');
    constexpr wchar_t renamedBackend[] = L"wb-dxvk-d3d9.dll";
    if (!basename || static_cast<size_t>(basename + 1 - path) + std::size(renamedBackend) > std::size(path))
        return FALSE;
    std::wmemcpy(basename + 1, renamedBackend, std::size(renamedBackend));

    const HMODULE user32 = warmUpUserDriver();
    if (!user32)
        return FALSE;
    HMODULE loaded = LoadLibraryExW(path, nullptr,
        LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32);
    if (!loaded) {
        const DWORD error = GetLastError();
        FreeLibrary(user32);
        SetLastError(error);
        return FALSE;
    }
    // Patched shared COM tables keep callable addresses in both DLLs for this process.
    if (!GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS | GET_MODULE_HANDLE_EX_FLAG_PIN,
        anchor, &self)) {
        const DWORD error = GetLastError();
        FreeLibrary(loaded);
        FreeLibrary(user32);
        SetLastError(error);
        return FALSE;
    }
    // Retain this user32 reference with the backend for the process lifetime.
    backendUser32 = user32;
    backend = loaded;
    return TRUE;
}

template<typename Function>
Function backendExport(LPCSTR name) {
    if (!InitOnceExecuteOnce(&backendOnce, openBackend, nullptr, nullptr)) {
        const DWORD error = GetLastError();
        report("load adjacent wb-dxvk-d3d9.dll", error ? HRESULT_FROM_WIN32(error) : D3DERR_NOTAVAILABLE);
        return nullptr;
    }
    const auto function = std::bit_cast<Function>(GetProcAddress(backend, name));
    if (!function)
        report("resolve adjacent DXVK export", HRESULT_FROM_WIN32(GetLastError()));
    return function;
}

SRWLOCK hookLock = SRWLOCK_INIT;

struct Hook {
    std::atomic<void*> original{};
    void** slot = nullptr; // Accessed only while hookLock is held.

    template<typename Function>
    Function native() const { return std::bit_cast<Function>(original.load(std::memory_order_acquire)); }
};

Hook createDeviceHook;
Hook additionalSwapchainHook;
Hook resetHook;
Hook devicePresentHook;
Hook swapchainPresentHook;

bool insideBackend(const void* address) {
    MEMORY_BASIC_INFORMATION region{};
    return VirtualQuery(address, &region, sizeof(region)) == sizeof(region)
        && region.State == MEM_COMMIT && region.AllocationBase == backend;
}

template<typename Object, typename Function>
bool install(Object* object, unsigned index, Hook& hook, Function replacement) {
    void** table;
    std::memcpy(&table, object, sizeof(table));
    if (!insideBackend(table) || !insideBackend(table + index))
        return false;
    void** const slot = table + index;
    void* const replacementAddress = std::bit_cast<void*>(replacement);

    WriteLock lock(hookLock);
    if (hook.slot)
        return hook.slot == slot && *slot == replacementAddress;
    if (!insideBackend(*slot))
        return false;
    DWORD originalProtection;
    if (!VirtualProtect(slot, sizeof(*slot), PAGE_READWRITE, &originalProtection))
        return false;

    void* const original = *slot;
    hook.slot = slot;
    hook.original.store(original, std::memory_order_release);
    InterlockedExchangePointer(slot, replacementAddress);
    DWORD ignored;
    if (!VirtualProtect(slot, sizeof(*slot), originalProtection, &ignored)) {
        InterlockedExchangePointer(slot, original);
        VirtualProtect(slot, sizeof(*slot), originalProtection, &ignored);
        return false;
    }
    return true;
}

bool normalize(const D3DPRESENT_PARAMETERS* requested, D3DPRESENT_PARAMETERS& offscreen) {
    if (!requested || !requested->BackBufferWidth || !requested->BackBufferHeight
        || requested->BackBufferFormat == D3DFMT_UNKNOWN)
        return false;
    offscreen = *requested;
    offscreen.hDeviceWindow = nullptr;
    offscreen.Windowed = TRUE;
    offscreen.FullScreen_RefreshRateInHz = 0;
    return true;
}

bool validReturned(const D3DPRESENT_PARAMETERS& actual, const D3DPRESENT_PARAMETERS& requested) {
    return !actual.hDeviceWindow && actual.Windowed && actual.BackBufferWidth == requested.BackBufferWidth
        && actual.BackBufferHeight == requested.BackBufferHeight && actual.BackBufferFormat == requested.BackBufferFormat;
}

struct Viewport {
    UINT width{};
    UINT height{};
    explicit operator bool() const { return width != 0; }
};

bool readDimension(LPCWSTR variable, UINT& dimension) {
    wchar_t value[5]{};
    SetLastError(ERROR_SUCCESS);
    const DWORD length = GetEnvironmentVariableW(variable, value, static_cast<DWORD>(std::size(value)));
    if (!length)
        return GetLastError() == ERROR_ENVVAR_NOT_FOUND;
    if (length >= std::size(value) || value[0] == L'0')
        return false;
    for (DWORD i = 0; i < length; ++i) {
        if (value[i] < L'0' || value[i] > L'9')
            return false;
        dimension = dimension * 10 + static_cast<UINT>(value[i] - L'0');
    }
    return dimension >= 2 && dimension <= 4096 && dimension % 2 == 0;
}

bool readViewport(Viewport& viewport) {
    return readDimension(L"WB_OFFSCREEN_WIDTH", viewport.width)
        && readDimension(L"WB_OFFSCREEN_HEIGHT", viewport.height)
        && ((viewport.width == 0) == (viewport.height == 0));
}

thread_local bool sizingWindow;
thread_local bool reenteredSizing;
thread_local HWND viewportWindow;
thread_local IDirect3DDevice9* viewportDevice;

class WindowSizing {
public:
    WindowSizing() { reenteredSizing = false; sizingWindow = true; }
    ~WindowSizing() { sizingWindow = false; }
    WindowSizing(const WindowSizing&) = delete;
    WindowSizing& operator=(const WindowSizing&) = delete;
};

bool rejectSizingReentry(const char* operation) {
    if (!sizingWindow)
        return false;
    reenteredSizing = true;
    report(operation, D3DERR_INVALIDCALL);
    return true;
}

template<typename Function>
Function windowProc(const char* name) {
    return std::bit_cast<Function>(GetProcAddress(backendUser32, name));
}

void logViewport(const char* stage, Viewport requested, const RECT& client, const D3DPRESENT_PARAMETERS& backbuffer) {
    char message[240]{};
    std::snprintf(message, sizeof(message),
        "wb d3d9: logical_geometry stage=%s requested=%ux%u client=%ldx%ld backbuffer=%ux%u\n",
        stage, requested.width, requested.height, client.right - client.left, client.bottom - client.top,
        backbuffer.BackBufferWidth, backbuffer.BackBufferHeight);
    shimTrace(message);
}

void logBackendViewport(const char* stage, const D3DPRESENT_PARAMETERS& backbuffer) {
    char message[128]{};
    std::snprintf(message, sizeof(message), "wb d3d9: logical_geometry stage=%s backend_backbuffer=%ux%u\n",
        stage, backbuffer.BackBufferWidth, backbuffer.BackBufferHeight);
    shimTrace(message);
}

bool exactClient(const RECT& client, Viewport requested) {
    return client.right - client.left == static_cast<LONG>(requested.width)
        && client.bottom - client.top == static_cast<LONG>(requested.height);
}

HRESULT verifyClientViewport(HWND window, Viewport viewport, D3DPRESENT_PARAMETERS& offscreen) {
    const auto windowOwner = windowProc<decltype(&GetWindowThreadProcessId)>("GetWindowThreadProcessId");
    const auto clientRect = windowProc<decltype(&GetClientRect)>("GetClientRect");
    DWORD ownerPid = 0;
    if (!window || !windowOwner || !clientRect || windowOwner(window, &ownerPid) != GetCurrentThreadId()
        || ownerPid != GetCurrentProcessId())
        return report("logical geometry requires a game HWND owned by the current process and thread", D3DERR_INVALIDCALL);

    RECT client{};
    if (!clientRect(window, &client) || client.right <= client.left || client.bottom <= client.top)
        return report("read positive original game client rectangle", D3DERR_INVALIDCALL);
    logViewport("before", viewport, client, offscreen);

    if (!exactClient(client, viewport)) {
        const auto windowLong = windowProc<decltype(&GetWindowLongW)>("GetWindowLongW");
        const auto getMenu = windowProc<decltype(&GetMenu)>("GetMenu");
        const auto getDpi = windowProc<decltype(&GetDpiForWindow)>("GetDpiForWindow");
        const auto adjust = windowProc<decltype(&AdjustWindowRectExForDpi)>("AdjustWindowRectExForDpi");
        const auto setPosition = windowProc<decltype(&SetWindowPos)>("SetWindowPos");
        if (!windowLong || !getMenu || !getDpi || !adjust || !setPosition)
            return report("resolve Win32 logical geometry APIs");

        SetLastError(ERROR_SUCCESS);
        const DWORD style = static_cast<DWORD>(windowLong(window, GWL_STYLE));
        if (!style && GetLastError() != ERROR_SUCCESS)
            return report("read original game window style", D3DERR_INVALIDCALL);
        SetLastError(ERROR_SUCCESS);
        const DWORD extendedStyle = static_cast<DWORD>(windowLong(window, GWL_EXSTYLE));
        if (!extendedStyle && GetLastError() != ERROR_SUCCESS)
            return report("read original game window extended style", D3DERR_INVALIDCALL);
        const BOOL hasMenu = !(style & WS_CHILD) && getMenu(window) != nullptr;
        const UINT dpi = getDpi(window);
        RECT outer{0, 0, static_cast<LONG>(viewport.width), static_cast<LONG>(viewport.height)};
        if (!dpi || !adjust(&outer, style, hasMenu, extendedStyle, dpi))
            return report("calculate game window frame at its current DPI", D3DERR_INVALIDCALL);
        const LONG outerWidth = outer.right - outer.left;
        const LONG outerHeight = outer.bottom - outer.top;
        if (outerWidth <= 0 || outerWidth > 32767 || outerHeight <= 0 || outerHeight > 32767)
            return report("invalid adjusted game window dimensions", D3DERR_INVALIDCALL);

        BOOL resized;
        {
            // Wine can send WM_WINDOWPOSCHANGED and WM_SIZE synchronously.
            // No graphics lock may be held while the game's WndProc runs.
            WindowSizing sizing;
            resized = setPosition(window, nullptr, 0, 0, outerWidth, outerHeight,
                SWP_NOMOVE | SWP_NOACTIVATE | SWP_NOZORDER | SWP_NOSENDCHANGING);
        }
        if (reenteredSizing)
            return report("abort logical geometry after nested CreateDevice or Reset", D3DERR_INVALIDCALL);
        if (!resized || !clientRect(window, &client))
            return report("resize and read the private game window", D3DERR_INVALIDCALL);
        if (!exactClient(client, viewport)) {
            logViewport("mismatch", viewport, client, offscreen);
            return report("private game client rectangle did not match its requested size", D3DERR_INVALIDCALL);
        }
    }

    offscreen.BackBufferWidth = viewport.width;
    offscreen.BackBufferHeight = viewport.height;
    logViewport("verified", viewport, client, offscreen);
    return D3D_OK;
}

SRWLOCK frameLock = SRWLOCK_INIT;
LONGLONG tickFrequency;
LONGLONG nextFrame;
uint64_t sequence;
thread_local bool forwardingDevicePresent;
thread_local wb_capture::PreviousPresent previousPresent;

LONGLONG sampleCounter() {
    LARGE_INTEGER counter{};
    return QueryPerformanceCounter(&counter) ? counter.QuadPart : -1;
}

bool waitForFrame() {
    LARGE_INTEGER counter{};
    if (!tickFrequency) {
        if (!QueryPerformanceFrequency(&counter) || counter.QuadPart <= 0)
            return false;
        tickFrequency = counter.QuadPart;
    }
    for (;;) {
        if (!QueryPerformanceCounter(&counter))
            return false;
        const LONGLONG remaining = nextFrame - counter.QuadPart;
        if (remaining <= 0) {
            nextFrame = counter.QuadPart + tickFrequency / framesPerSecond;
            return true;
        }
        Sleep(static_cast<DWORD>((remaining * 1000 + tickFrequency - 1) / tickFrequency));
    }
}

PFN_vkSetDebugUtilsObjectNameEXT markerFunction(VkDevice device) {
    // The procedure resolves through the public guest library even when DXVK
    // selected winevulkan.dll directly. These are guest Vulkan handles.
    static const auto getProc = [] {
        const HMODULE vulkan = LoadLibraryExW(L"vulkan-1.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32);
        return vulkan ? std::bit_cast<PFN_vkGetDeviceProcAddr>(GetProcAddress(vulkan, "vkGetDeviceProcAddr")) : nullptr;
    }();
    return getProc ? std::bit_cast<PFN_vkSetDebugUtilsObjectNameEXT>(
        getProc(device, "vkSetDebugUtilsObjectNameEXT")) : nullptr;
}

HRESULT captureSwapchain(IDirect3DSwapChain9* swapchain, LONGLONG entry, uint64_t& frame) {
    const auto beforeLock = sampleCounter();
    WriteLock lock(frameLock);
    const auto beforePace = sampleCounter();
    if (!waitForFrame())
        return report("30 Hz QPC frame pacing");
    const auto afterPace = sampleCounter();

    IDirect3DDevice9* rawDevice = nullptr;
    HRESULT result = swapchain->GetDevice(&rawDevice);
    ComPtr<IDirect3DDevice9> device(rawDevice);
    if (FAILED(result) || !device)
        return report("swapchain GetDevice", FAILED(result) ? result : D3DERR_NOTAVAILABLE);
    result = device->TestCooperativeLevel();
    if (FAILED(result))
        return result;
    void* rawInterop = nullptr;
    result = device->QueryInterface(interopDeviceIID, &rawInterop);
    ComPtr<ID3D9VkInteropDevice> interop(static_cast<ID3D9VkInteropDevice*>(rawInterop));
    if (FAILED(result) || !interop)
        return report("device Vulkan interop", FAILED(result) ? result : D3DERR_NOTAVAILABLE);

    const auto beforeFlush = sampleCounter();
    interop->FlushRenderingCommands();
    const auto afterFlush = sampleCounter();
    IDirect3DSurface9* rawSurface = nullptr;
    result = swapchain->GetBackBuffer(0, D3DBACKBUFFER_TYPE_MONO, &rawSurface);
    ComPtr<IDirect3DSurface9> surface(rawSurface);
    if (FAILED(result) || !surface)
        return report("swapchain GetBackBuffer", FAILED(result) ? result : D3DERR_NOTAVAILABLE);
    void* rawTexture = nullptr;
    result = surface->QueryInterface(interopTextureIID, &rawTexture);
    ComPtr<ID3D9VkInteropTexture> texture(static_cast<ID3D9VkInteropTexture*>(rawTexture));
    if (FAILED(result) || !texture)
        return report("backbuffer Vulkan interop", FAILED(result) ? result : D3DERR_NOTAVAILABLE);

    VkImage image = VK_NULL_HANDLE;
    VkImageLayout layout = VK_IMAGE_LAYOUT_UNDEFINED;
    VkImageCreateInfo info{};
    info.sType = VK_STRUCTURE_TYPE_IMAGE_CREATE_INFO;
    result = texture->GetVulkanImageInfo(&image, &layout, &info);
    if (FAILED(result) || !image || layout == VK_IMAGE_LAYOUT_UNDEFINED || info.format == VK_FORMAT_UNDEFINED
        || !info.extent.width || !info.extent.height || info.extent.depth != 1
        || info.samples != VK_SAMPLE_COUNT_1_BIT || !(info.usage & VK_IMAGE_USAGE_TRANSFER_SRC_BIT))
        return report("verify backbuffer VkImage", FAILED(result) ? result : D3DERR_NOTAVAILABLE);

    VkDevice vkDevice = VK_NULL_HANDLE;
    VkQueue queue = VK_NULL_HANDLE;
    uint32_t queueFamily = UINT32_MAX;
    uint32_t queueIndex = UINT32_MAX;
    interop->GetVulkanHandles(nullptr, nullptr, &vkDevice);
    interop->GetSubmissionQueue(&queue, &queueIndex, &queueFamily);
    if (!vkDevice || !queue || queueFamily == UINT32_MAX || queueIndex != 0)
        return report("verify guest Vulkan queue family and queue index zero");
    const auto setObjectName = markerFunction(vkDevice);
    if (!setObjectName)
        return report("resolve vkSetDebugUtilsObjectNameEXT");

    frame = ++sequence;
    auto timing = previousPresent.next(frame, entry, tickFrequency);
    timing.lock = wb_capture::elapsed_us(beforeLock, beforePace, tickFrequency);
    timing.pace = wb_capture::elapsed_us(beforePace, afterPace, tickFrequency);
    timing.flush = wb_capture::elapsed_us(beforeFlush, afterFlush, tickFrequency);
    char marker[320]{};
    const int length = std::snprintf(marker, sizeof(marker), "WB_OFFSCREEN_FRAME_V2:%u:%u:%u:%u:%llu:%u:%u",
        info.extent.width, info.extent.height, static_cast<unsigned>(info.format), static_cast<unsigned>(layout),
        static_cast<unsigned long long>(frame), queueFamily, queueIndex);
    if (length <= 0 || static_cast<size_t>(length) >= sizeof(marker))
        return report("format frame marker");

    VkDebugUtilsObjectNameInfoEXT name{};
    name.sType = VK_STRUCTURE_TYPE_DEBUG_UTILS_OBJECT_NAME_INFO_EXT;
    name.objectType = VK_OBJECT_TYPE_IMAGE;
    name.objectHandle = image;
    name.pObjectName = marker;
    VkResult markResult;
    {
        const auto beforeQueue = sampleCounter();
        SubmissionLock submission(*interop);
        timing.queue = wb_capture::elapsed_us(beforeQueue, sampleCounter(), tickFrequency);
        const auto space = sizeof(marker) - length;
        const int written = timing.format(marker + length, space);
        if (written <= 0 || static_cast<size_t>(written) >= space)
            return report("format frame timing");
        markResult = setObjectName(vkDevice, &name);
    }
    return markResult == VK_SUCCESS ? D3D_OK : report("publish Vulkan frame marker");
}

HRESULT STDMETHODCALLTYPE onSwapchainPresent(IDirect3DSwapChain9* self, const RECT* source, const RECT* destination,
                                             HWND, const RGNDATA* dirty, DWORD flags) {
    const auto native = swapchainPresentHook.native<decltype(&onSwapchainPresent)>();
    if (forwardingDevicePresent)
        return native(self, source, destination, nullptr, dirty, flags);
    const auto entry = sampleCounter();
    uint64_t frame{};
    const HRESULT capture = captureSwapchain(self, entry, frame);
    if (FAILED(capture))
        return capture;
    const auto forward = sampleCounter();
    const auto result = native(self, source, destination, nullptr, dirty, flags);
    previousPresent = {frame, entry, forward, sampleCounter()};
    return result;
}

bool installImplicitSwapchain(IDirect3DDevice9* device) {
    IDirect3DSwapChain9* rawSwapchain = nullptr;
    const HRESULT result = device->GetSwapChain(0, &rawSwapchain);
    ComPtr<IDirect3DSwapChain9> swapchain(rawSwapchain);
    return SUCCEEDED(result) && swapchain
        && install(swapchain.get(), swapchainPresentSlot, swapchainPresentHook, onSwapchainPresent);
}

HRESULT STDMETHODCALLTYPE onDevicePresent(IDirect3DDevice9* self, const RECT* source, const RECT* destination,
                                          HWND, const RGNDATA* dirty) {
    const auto entry = sampleCounter();
    IDirect3DSwapChain9* rawSwapchain = nullptr;
    const HRESULT result = self->GetSwapChain(0, &rawSwapchain);
    ComPtr<IDirect3DSwapChain9> swapchain(rawSwapchain);
    if (FAILED(result) || !swapchain)
        return report("device GetSwapChain", FAILED(result) ? result : D3DERR_NOTAVAILABLE);
    uint64_t frame{};
    const HRESULT capture = captureSwapchain(swapchain.get(), entry, frame);
    if (FAILED(capture))
        return capture;

    struct ForwardDevicePresent {
        ForwardDevicePresent() { forwardingDevicePresent = true; }
        ~ForwardDevicePresent() { forwardingDevicePresent = false; }
    } forwarding;
    const auto forward = sampleCounter();
    const auto presented = devicePresentHook.native<decltype(&onDevicePresent)>()(self, source, destination, nullptr, dirty);
    previousPresent = {frame, entry, forward, sampleCounter()};
    return presented;
}

HRESULT STDMETHODCALLTYPE onReset(IDirect3DDevice9* self, D3DPRESENT_PARAMETERS* requested) {
    if (rejectSizingReentry("refuse nested Reset during logical window sizing"))
        return D3DERR_INVALIDCALL;
    Viewport viewport;
    if (!readViewport(viewport))
        return report("WB_OFFSCREEN_WIDTH and WB_OFFSCREEN_HEIGHT must both be even integers from 2 to 4096", D3DERR_INVALIDCALL);
    D3DPRESENT_PARAMETERS offscreen{};
    if (!normalize(requested, offscreen))
        return report("Reset requires explicit backbuffer dimensions and format", D3DERR_INVALIDCALL);
    if (viewport) {
        if (self != viewportDevice || (requested->hDeviceWindow && requested->hDeviceWindow != viewportWindow))
            return report("Reset requires the original geometry-owned device and window on their owner thread", D3DERR_INVALIDCALL);
        const HRESULT sized = verifyClientViewport(viewportWindow, viewport, offscreen);
        if (FAILED(sized))
            return sized;
    }
    const D3DPRESENT_PARAMETERS expected = offscreen;
    WriteLock lock(frameLock);
    const HRESULT result = resetHook.native<decltype(&onReset)>()(self, &offscreen);
    if (FAILED(result))
        return report("DXVK Reset", result);
    if (!validReturned(offscreen, expected) || !installImplicitSwapchain(self))
        return report("verify reset offscreen implicit swapchain");
    if (viewport)
        logBackendViewport("reset_device", offscreen);
    *requested = offscreen;
    return result;
}

HRESULT STDMETHODCALLTYPE onAdditionalSwapchain(IDirect3DDevice9* self, D3DPRESENT_PARAMETERS* requested,
                                               IDirect3DSwapChain9** output) {
    if (!output)
        return D3DERR_INVALIDCALL;
    *output = nullptr;
    D3DPRESENT_PARAMETERS offscreen{};
    if (!normalize(requested, offscreen))
        return report("additional swapchain requires explicit backbuffer dimensions and format", D3DERR_INVALIDCALL);
    WriteLock lock(frameLock);
    IDirect3DSwapChain9* rawSwapchain = nullptr;
    const HRESULT result = additionalSwapchainHook.native<decltype(&onAdditionalSwapchain)>()(self, &offscreen, &rawSwapchain);
    ComPtr<IDirect3DSwapChain9> swapchain(rawSwapchain);
    if (FAILED(result))
        return report("DXVK CreateAdditionalSwapChain", result);
    if (!swapchain || !validReturned(offscreen, *requested)
        || !install(swapchain.get(), swapchainPresentSlot, swapchainPresentHook, onSwapchainPresent))
        return report("verify additional offscreen swapchain");
    *requested = offscreen;
    *output = swapchain.release();
    return result;
}

HRESULT STDMETHODCALLTYPE onCreateDevice(IDirect3D9* self, UINT adapter, D3DDEVTYPE type, HWND focus, DWORD behavior,
                                         D3DPRESENT_PARAMETERS* requested, IDirect3DDevice9** output) {
    if (output)
        *output = nullptr;
    if (rejectSizingReentry("refuse nested CreateDevice during logical window sizing") || !output)
        return D3DERR_INVALIDCALL;
    Viewport viewport;
    if (!readViewport(viewport))
        return report("WB_OFFSCREEN_WIDTH and WB_OFFSCREEN_HEIGHT must both be even integers from 2 to 4096", D3DERR_INVALIDCALL);
    D3DPRESENT_PARAMETERS offscreen{};
    if (type != D3DDEVTYPE_HAL || (behavior & D3DCREATE_ADAPTERGROUP_DEVICE) || !normalize(requested, offscreen))
        return report("CreateDevice requires single-head HAL and explicit backbuffer dimensions and format", D3DERR_INVALIDCALL);

    const HWND window = requested->hDeviceWindow ? requested->hDeviceWindow : focus;
    if (viewport) {
        const HRESULT sized = verifyClientViewport(window, viewport, offscreen);
        if (FAILED(sized))
            return sized;
    }
    const D3DPRESENT_PARAMETERS expected = offscreen;
    IDirect3DDevice9* rawDevice = nullptr;
    const HRESULT result = createDeviceHook.native<decltype(&onCreateDevice)>()(self, adapter, type, nullptr, behavior,
        &offscreen, &rawDevice);
    ComPtr<IDirect3DDevice9> device(rawDevice);
    if (FAILED(result))
        return report("DXVK null/null windowed CreateDevice", result);
    if (!device || !validReturned(offscreen, expected) || !installImplicitSwapchain(device.get())
        || !install(device.get(), additionalSwapchainSlot, additionalSwapchainHook, onAdditionalSwapchain)
        || !install(device.get(), resetSlot, resetHook, onReset)
        || !install(device.get(), devicePresentSlot, devicePresentHook, onDevicePresent))
        return report("verify null/null windowed device hooks");
    if (viewport) {
        viewportWindow = window;
        viewportDevice = device.get();
        logBackendViewport("created_device", offscreen);
    }
    *requested = offscreen;
    *output = device.release();
    return result;
}

} // namespace

extern "C" IDirect3D9* WINAPI Direct3DCreate9(UINT sdk) {
    const auto create = backendExport<decltype(&Direct3DCreate9)>("Direct3DCreate9");
    if (!create)
        return nullptr;
    ComPtr<IDirect3D9> d3d(create(sdk));
    if (!d3d || !install(d3d.get(), createDeviceSlot, createDeviceHook, onCreateDevice)) {
        report("create ordinary DXVK D3D9 interface and install CreateDevice hook");
        return nullptr;
    }
    return d3d.release();
}

extern "C" HRESULT WINAPI Direct3DCreate9Ex(UINT, IDirect3D9Ex** output) {
    if (output)
        *output = nullptr;
    return report("ordinary D3D9 shim does not support Ex", E_NOTIMPL);
}

extern "C" IDirect3D9* WINAPI Direct3DCreate9On12(UINT, void*, UINT) {
    report("ordinary D3D9 shim does not support 9On12", E_NOTIMPL);
    return nullptr;
}

extern "C" HRESULT WINAPI Direct3DCreate9On12Ex(UINT, void*, UINT, IDirect3D9Ex** output) {
    if (output)
        *output = nullptr;
    return report("ordinary D3D9 shim does not support 9On12 Ex", E_NOTIMPL);
}

// Keep the other pinned DXVK exports available without a PE forwarder, which
// would resolve the backend through a separate DLL search path.
extern "C" int WINAPI D3DPERF_BeginEvent(D3DCOLOR color, LPCWSTR name) {
    const auto function = backendExport<decltype(&D3DPERF_BeginEvent)>("D3DPERF_BeginEvent");
    return function ? function(color, name) : -1;
}
extern "C" int WINAPI D3DPERF_EndEvent() {
    const auto function = backendExport<decltype(&D3DPERF_EndEvent)>("D3DPERF_EndEvent");
    return function ? function() : -1;
}
extern "C" DWORD WINAPI D3DPERF_GetStatus() {
    const auto function = backendExport<decltype(&D3DPERF_GetStatus)>("D3DPERF_GetStatus");
    return function ? function() : 0;
}
extern "C" BOOL WINAPI D3DPERF_QueryRepeatFrame() {
    const auto function = backendExport<decltype(&D3DPERF_QueryRepeatFrame)>("D3DPERF_QueryRepeatFrame");
    return function ? function() : FALSE;
}
extern "C" void WINAPI D3DPERF_SetMarker(D3DCOLOR color, LPCWSTR name) {
    if (const auto function = backendExport<decltype(&D3DPERF_SetMarker)>("D3DPERF_SetMarker"))
        function(color, name);
}
extern "C" void WINAPI D3DPERF_SetOptions(DWORD options) {
    if (const auto function = backendExport<decltype(&D3DPERF_SetOptions)>("D3DPERF_SetOptions"))
        function(options);
}
extern "C" void WINAPI D3DPERF_SetRegion(D3DCOLOR color, LPCWSTR name) {
    if (const auto function = backendExport<decltype(&D3DPERF_SetRegion)>("D3DPERF_SetRegion"))
        function(color, name);
}
extern "C" int WINAPI DebugSetLevel() {
    const auto function = backendExport<decltype(&DebugSetLevel)>("DebugSetLevel");
    return function ? function() : 0;
}
extern "C" void WINAPI DebugSetMute() {
    if (const auto function = backendExport<decltype(&DebugSetMute)>("DebugSetMute"))
        function();
}
extern "C" void WINAPI PSGPError(void* vertices, UINT error, UINT count) {
    if (const auto function = backendExport<decltype(&PSGPError)>("PSGPError"))
        function(vertices, error, count);
}
extern "C" void WINAPI PSGPSampleTexture(void* vertices, UINT count, float (*first)[4], UINT stages, float (*second)[4]) {
    if (const auto function = backendExport<decltype(&PSGPSampleTexture)>("PSGPSampleTexture"))
        function(vertices, count, first, stages, second);
}
extern "C" void* WINAPI Direct3DShaderValidatorCreate9() {
    const auto function = backendExport<decltype(&Direct3DShaderValidatorCreate9)>("Direct3DShaderValidatorCreate9");
    return function ? function() : nullptr;
}
extern "C" int WINAPI Direct3D9EnableMaximizedWindowedModeShim(UINT value) {
    const auto function = backendExport<decltype(&Direct3D9EnableMaximizedWindowedModeShim)>("Direct3D9EnableMaximizedWindowedModeShim");
    return function ? function(value) : 0;
}
extern "C" void WINAPI Direct3D9ForceHybridEnumeration(UINT value) {
    if (const auto function = backendExport<decltype(&Direct3D9ForceHybridEnumeration)>(MAKEINTRESOURCEA(16)))
        function(value);
}
extern "C" void WINAPI DXVK_RegisterAnnotation(void* annotation) {
    if (const auto function = backendExport<decltype(&DXVK_RegisterAnnotation)>(MAKEINTRESOURCEA(28257)))
        function(annotation);
}
extern "C" void WINAPI DXVK_UnRegisterAnnotation(void* annotation) {
    if (const auto function = backendExport<decltype(&DXVK_UnRegisterAnnotation)>(MAKEINTRESOURCEA(28258)))
        function(annotation);
}
