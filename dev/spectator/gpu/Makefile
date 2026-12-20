.DEFAULT_GOAL := all

ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
BUILD ?= $(ROOT)/build
CXX ?= g++
MINGW_CXX ?= i686-w64-mingw32-g++-posix
MINGW_CC ?= i686-w64-mingw32-gcc-posix
PKG_CONFIG ?= pkg-config
PYTHON ?= python3
FFMPEG ?= ffmpeg
OBJDUMP ?= objdump
FFMPEG_CFLAGS ?= $(shell $(PKG_CONFIG) --cflags libavformat libavcodec libavutil 2>/dev/null)
FFMPEG_LIBS ?= $(shell $(PKG_CONFIG) --libs libavformat libavcodec libavutil 2>/dev/null)

CPPFLAGS += -I$(ROOT)/interop/include -I$(ROOT)/front/include $(FFMPEG_CFLAGS)
CXXFLAGS += -std=c++20 -O2 -Wall -Wextra -Werror -Wno-missing-field-initializers
CROSS_CPPFLAGS := -I$(ROOT)/front/include
CROSS_CXXFLAGS := -std=c++20 -O2 -Wall -Wextra -Werror
VULKAN_HEADERS := $(wildcard $(ROOT)/front/include/vulkan/*.h $(ROOT)/front/include/vk_video/*.h)
CODEC_HEADERS := $(wildcard $(ROOT)/interop/include/ffnvcodec/*.h)

.PHONY: all test help
all: $(BUILD)/libwb_gpu_capture.so $(BUILD)/d3d9.dll $(BUILD)/VkLayer_wb_gpu_capture.json $(BUILD)/verify-slots.o $(BUILD)/wb-scoped-input.exe

$(BUILD):
	mkdir -p "$@"

$(BUILD)/libwb_gpu_capture.so: $(ROOT)/layer/capture_layer.cpp $(ROOT)/layer/capture_control.h $(ROOT)/interop/host_encoder.cpp $(ROOT)/interop/host_encoder.h $(VULKAN_HEADERS) $(CODEC_HEADERS) $(ROOT)/Makefile | $(BUILD)
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -fPIC -shared -Wl,-Bsymbolic -o "$@" $(ROOT)/layer/capture_layer.cpp $(ROOT)/interop/host_encoder.cpp $(FFMPEG_LIBS) -ldl

$(BUILD)/d3d9.dll: $(ROOT)/front/shim/d3d9_shim.cpp $(ROOT)/front/shim/d3d9_shim.def $(ROOT)/front/dxvk_d3d9_interop.hpp $(VULKAN_HEADERS) $(ROOT)/Makefile | $(BUILD)
	$(MINGW_CXX) $(CROSS_CPPFLAGS) $(CROSS_CXXFLAGS) -shared -static -Wl,--no-insert-timestamp -o "$@" $(ROOT)/front/shim/d3d9_shim.cpp $(ROOT)/front/shim/d3d9_shim.def -luser32

$(BUILD)/VkLayer_wb_gpu_capture.json: $(ROOT)/layer/VkLayer_wb_gpu_capture.json | $(BUILD)
	cp "$<" "$@"

$(BUILD)/verify-slots.o: $(ROOT)/front/shim/verify_slots.cpp $(ROOT)/Makefile | $(BUILD)
	$(MINGW_CXX) $(CROSS_CXXFLAGS) -c "$<" -o "$@"

$(BUILD)/wb-scoped-input.exe: $(ROOT)/front/input/wb_scoped_input.c $(ROOT)/Makefile | $(BUILD)
	$(MINGW_CC) -std=c11 -O2 -Wall -Wextra -Werror -municode -Wl,--no-insert-timestamp -o "$@" "$<" -luser32

$(BUILD)/mux-test: $(ROOT)/interop/mux-test/mux_test.cpp $(ROOT)/interop/host_encoder.cpp $(ROOT)/interop/host_encoder.h $(VULKAN_HEADERS) $(CODEC_HEADERS) $(ROOT)/Makefile | $(BUILD)
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -Wno-subobject-linkage -ffunction-sections -fdata-sections -Wl,--gc-sections,-z,defs -o "$@" "$<" $(FFMPEG_LIBS) -ldl

$(BUILD)/control-test: $(ROOT)/interop/mux-test/control_test.cpp $(ROOT)/layer/capture_control.h $(ROOT)/interop/host_encoder.cpp $(ROOT)/interop/host_encoder.h $(VULKAN_HEADERS) $(CODEC_HEADERS) $(ROOT)/Makefile | $(BUILD)
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -Wno-subobject-linkage -ffunction-sections -fdata-sections -Wl,--gc-sections,-z,defs -o "$@" "$<" $(FFMPEG_LIBS) -ldl

$(BUILD)/libwb_gpu_capture.so $(BUILD)/d3d9.dll $(BUILD)/control-test: $(ROOT)/frame_timing.h

# Builds both bridges, but runs only the local-media software mux/decoder tests.
# No Wine, game client, display, CUDA or NVIDIA driver is needed for this target.
test: all $(BUILD)/mux-test $(BUILD)/control-test
	"$(BUILD)/control-test"
	$(PYTHON) -B $(ROOT)/tests/test_mux.py --mux-test "$(BUILD)/mux-test" --ffmpeg "$(FFMPEG)" --bridge "$(BUILD)/d3d9.dll" --objdump "$(OBJDUMP)"

help:
	@printf '%s\n' 'make all: build the RTX 4090 capture layer and PE32 D3D9 bridge' 'make test: compile both targets and run CPU-only capture-control/timestamp/output tests' 'Builds are not installed or enabled globally. Runtime use needs an explicitly scoped copied client.' 'Fixed 30 fps cap; bounded by default, explicit unlimited mode requires an owned stop file.'
