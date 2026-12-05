#define CINTERFACE
#include <d3d9.h>
#include <cstddef>

static_assert(sizeof(void*) == 4);
static_assert(offsetof(IDirect3D9Vtbl, CreateDevice) == 16 * sizeof(void*));
static_assert(offsetof(IDirect3DDevice9Vtbl, CreateAdditionalSwapChain) == 13 * sizeof(void*));
static_assert(offsetof(IDirect3DDevice9Vtbl, Reset) == 16 * sizeof(void*));
static_assert(offsetof(IDirect3DDevice9Vtbl, Present) == 17 * sizeof(void*));
static_assert(offsetof(IDirect3DSwapChain9Vtbl, Present) == 3 * sizeof(void*));
