// One copied observer, one private PipeWire core. Never reconnect or write media to disk.
#define _GNU_SOURCE
#include <pipewire/pipewire.h>
#include <spa/param/audio/format-utils.h>
#include <spa/buffer/meta.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#include <errno.h>
#include <poll.h>
#include <stdio.h>
#include <unistd.h>
#include <limits.h>

static struct pw_loop *control;
static struct pw_core *core;
static struct pw_registry *registry;
static struct pw_stream *stream;
static uint32_t sink = PW_ID_ANY, client = PW_ID_ANY;
static uint32_t writers[2] = {PW_ID_ANY, PW_ID_ANY};
static uint32_t serial;
static int channel = -1, ready = -1, launcher, renderer, pulse, peer_fd = -1, setup, fence;
static bool started, format_ok, authenticated;
static uint64_t next_tick;
static struct spa_hook core_hook, registry_hook, stream_hook, client_hook;
static const char *tag;
static struct {
    uint32_t id, out, in, op, ip;
    bool active;
    struct spa_hook hook;
} links[6]; // Two playback stereo pairs share sink ports; monitor has its own pair.
static unsigned nlinks;
/* Blocks waiting for the graph's acknowledgement or for the camera to read.
 * A full queue drops new blocks. The reader sees the hole in the count. */
#define SLOTS 64
#define FRAMES 8192
static struct packet {
    uint64_t tick, low, high, frames, launcher, root;
    uint8_t data[FRAMES * 4];
} packets[SLOTS];
static unsigned head, tail, fenced; // Running counts. fenced: end of the acknowledged part.
static bool fencing;

/* Name the failed check in the log and to the camera, then end. */
static void stop_at(int line) {
    int32_t code = line;
    fprintf(stderr, "scene-audio stopped at line %d\n", line);
    if (channel >= 0) (void)!send(channel, &code, sizeof(code), MSG_DONTWAIT | MSG_NOSIGNAL);
    _exit(1);
}
#define stop() stop_at(__LINE__)
static const char *prop(const struct spa_dict *p, const char *key) {
    const char *v = p ? spa_dict_lookup(p, key) : NULL;
    return v ? v : "";
}
static uint32_t number(const char *v) {
    char *end;
    unsigned long n = strtoul(v, &end, 10);
    if (!*v || *end || n >= UINT32_MAX) stop();
    return n;
}
static bool descendant(int pid) {
    while (pid > 1 && pid != renderer) {
        char path[64], line[4096];
        snprintf(path, sizeof(path), "/proc/%d/stat", pid);
        FILE *fp = fopen(path, "r");
        if (!fp) return false;
        bool ok = fgets(line, sizeof(line), fp) != NULL;
        fclose(fp);
        char *tail = ok ? strrchr(line, ')') : NULL;
        int parent;
        if (!tail || sscanf(tail, ") %*c %d", &parent) != 1 || parent == pid) return false;
        pid = parent;
    }
    return pid == renderer;
}
static void lost(void *data, int fd, uint32_t mask) {
    (void)data; (void)fd; (void)mask;
    stop();
}
static int watch_pid(int pid) {
    int fd = syscall(SYS_pidfd_open, pid, 0);
    if (fd < 0 || !pw_loop_add_io(control, fd, SPA_IO_IN, true, lost, NULL)) stop();
    return fd;
}
static void peer_info(void *data, const struct pw_client_info *info) {
    (void)data;
    if (authenticated || info->id != client) stop();
    const struct spa_dict *p = info->props;
    int pid = number(prop(p, PW_KEY_APP_PROCESS_ID));
    int peer = number(prop(p, PW_KEY_SEC_PID));
    // Pulse runs as the core peer. Require our private proxy, an inherited
    // per-launch marker and the live renderer process tree together.
    if (number(prop(p, PW_KEY_SEC_UID)) != getuid() || peer != pulse ||
        strcmp(prop(p, "wb.scene"), tag) || pid <= 1) stop();
    peer_fd = watch_pid(pid);
    if (peer_fd < 0 || !descendant(pid)) stop();
    authenticated = true;
}
static const struct pw_client_events peer_events = { PW_VERSION_CLIENT_EVENTS, .info = peer_info };
static void link_info(void *data, const struct pw_link_info *info) {
    typeof(links[0]) *l = data;
    if (started || l->id != info->id || info->state == PW_LINK_STATE_ERROR) stop();
    l->out = info->output_node_id;
    l->in = info->input_node_id;
    l->op = info->output_port_id;
    l->ip = info->input_port_id;
    l->active = info->state == PW_LINK_STATE_ACTIVE;
}
static const struct pw_link_events link_events = { PW_VERSION_LINK_EVENTS, .info = link_info };
static void added(void *data, uint32_t id, uint32_t perms, const char *type,
                  uint32_t version, const struct spa_dict *props) {
    (void)data; (void)perms; (void)version;
    if (!strcmp(type, PW_TYPE_INTERFACE_Link)) {
        if (started || nlinks >= 6) stop();
        typeof(links[0]) *l = &links[nlinks++];
        l->id = id;
        struct pw_link *link = pw_registry_bind(registry, id, type, PW_VERSION_LINK, 0);
        if (!link || pw_link_add_listener(link, &l->hook, &link_events, l) < 0) stop();
    } else if (!strcmp(type, PW_TYPE_INTERFACE_Node)) {
        const char *mc = prop(props, PW_KEY_MEDIA_CLASS);
        if (!strcmp(mc, "Audio/Sink")) {
            if (sink != PW_ID_ANY || strcmp(prop(props, PW_KEY_NODE_NAME), "wb_game")) stop();
            sink = id;
            serial = number(prop(props, PW_KEY_OBJECT_SERIAL));
        } else if (!strcmp(mc, "Stream/Output/Audio")) {
            unsigned slot = writers[0] == PW_ID_ANY ? 0 :
                            writers[1] == PW_ID_ANY ? 1 : 2;
            uint32_t owner = number(prop(props, PW_KEY_CLIENT_ID));
            if (slot == 2 || (client != PW_ID_ANY && owner != client)) stop();
            writers[slot] = id;
            if (client == PW_ID_ANY) {
                client = owner;
                struct pw_client *c = pw_registry_bind(registry, client, PW_TYPE_INTERFACE_Client,
                                                      PW_VERSION_CLIENT, 0);
                if (!c || pw_client_add_listener(c, &client_hook, &peer_events, NULL) < 0) stop();
            }
        } else if (!strcmp(mc, "Stream/Input/Audio")) {
            if (!stream || strcmp(prop(props, PW_KEY_NODE_NAME), "wb_scene_reader")) stop();
        } else if (!strncmp(mc, "Audio/", 6) || !strncmp(mc, "Stream/", 7)) stop();
    }
}
static void removed(void *data, uint32_t id) {
    (void)data;
    if (id == writers[0] || id == writers[1] || id == client || id == sink) stop();
    for (unsigned i=0; i<nlinks; i++) if (links[i].id == id) stop();
}
static const struct pw_registry_events events = {
    PW_VERSION_REGISTRY_EVENTS, .global = added, .global_remove = removed
};
static bool verified(void) {
    unsigned outputs = writers[1] == PW_ID_ANY ? 1 : 2;
    if (!authenticated || !format_ok || nlinks != 2 * (outputs + 1)) return false;
    struct pollfd fd = { .fd = peer_fd, .events = POLLIN };
    if (poll(&fd, 1, 0) != 0 || getppid() == 1) stop();
    unsigned playback[2] = {0, 0}, monitor = 0;
    for (unsigned i=0; i<nlinks; i++) {
        typeof(links[0]) *l = &links[i];
        if (!l->active) return false;
        if (l->in == sink && l->out == writers[0]) playback[0]++;
        else if (outputs == 2 && l->in == sink && l->out == writers[1]) playback[1]++;
        else if (l->out == sink && l->in == pw_stream_get_node_id(stream)) monitor++;
        else stop();
        for (unsigned j=0; j<i; j++)
            if (l->op == links[j].op ||
                (l->in == pw_stream_get_node_id(stream) && l->ip == links[j].ip) ||
                (l->in == sink && links[j].in == sink && l->out == links[j].out &&
                 l->ip == links[j].ip)) stop();
    }
    return playback[0] == 2 && (outputs == 1 || playback[1] == 2) && monitor == 2;
}
static void params(void *data, uint32_t id, const struct spa_pod *pod) {
    (void)data;
    if (id != SPA_PARAM_Format) return;
    if (started) stop();
    struct spa_audio_info_raw raw = {0};
    format_ok = pod && spa_format_audio_raw_parse(pod, &raw) >= 0 &&
        raw.format == SPA_AUDIO_FORMAT_S16_LE && raw.rate == 48000 && raw.channels == 2 &&
        raw.position[0] == SPA_AUDIO_CHANNEL_FL && raw.position[1] == SPA_AUDIO_CHANNEL_FR;
}
static void state(void *data, enum pw_stream_state old, enum pw_stream_state now, const char *error) {
    (void)data; (void)old; (void)error;
    if (now == PW_STREAM_STATE_ERROR || (started && now != PW_STREAM_STATE_STREAMING)) stop();
}
static uint64_t ns(clockid_t clock) {
    struct timespec ts;
    if (clock_gettime(clock, &ts)) stop();
    return (uint64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}
static void sync_core(void) {
    if (fencing || head == tail) return;
    if ((fence = pw_core_sync(core, PW_ID_CORE, 0)) < 0) stop();
    fenced = tail;
    fencing = true;
}
/* Copy one block. Skipping one leaves a hole in the count, never a wrong time. */
static void take(struct pw_buffer *b) {
    if (!verified()) {
        if (started) stop();
        return;
    }
    if (tail - head == SLOTS) return;
    struct pw_time t = {0};
    if (pw_stream_get_time_n(stream, &t, sizeof(t)) < 0 ||
        t.rate.num != 1 || t.rate.denom != 48000 || t.now <= 0 || t.delay < 0 ||
        b->buffer->n_datas != 1) stop();
    if (b->time > (uint64_t)t.now || t.buffered) return;
    struct spa_data *d = b->buffer->datas;
    struct spa_chunk *c = d->chunk;
    struct spa_meta_header *h = spa_buffer_find_meta_data(b->buffer, SPA_META_Header, sizeof(*h));
    if (!d->data || !c) stop();
    // Empty, corrupted and discontinuous blocks carry no usable sound.
    if (!c->size || c->flags || (h && (h->offset || (h->flags & (SPA_META_HEADER_FLAG_DISCONT |
            SPA_META_HEADER_FLAG_CORRUPTED | SPA_META_HEADER_FLAG_GAP))))) return;
    if (c->size % 4 || c->stride != 4 || c->size > sizeof(packets[0].data) ||
        c->offset > d->maxsize || c->size > d->maxsize-c->offset) stop();
    /* The stream reports its newest cycle. A block that waited in the queue
     * is older by the time between the two cycles. */
    uint64_t behind = (((uint64_t)t.now - b->time) * 48000 + 500000000) / 1000000000;
    if (t.ticks < (uint64_t)t.delay + behind) {
        if (started) stop();
        return;
    }
    struct packet *p = &packets[tail % SLOTS];
    p->tick = t.ticks - t.delay - behind;
    p->frames = c->size / 4;
    if (started && p->tick < next_tick) {
        // A changed cycle can overlap the block before it. Drop this one and
        // go on from the count. A real step back still ends the sound.
        if (next_tick - p->tick > 48000) stop();
        return;
    }
    // An interruption between the reads widens the bounds. Keep the closest try.
    uint64_t before = 0, wall = 0, after = 0;
    for (int i=0; i<16 && (!i || after - before > 1000); i++) {
        uint64_t x = ns(CLOCK_MONOTONIC), w = ns(CLOCK_REALTIME), y = ns(CLOCK_MONOTONIC);
        if (y < x) stop();
        if (!i || y - x < after - before) before = x, wall = w, after = y;
    }
    if (before < b->time) stop();
    __int128 delay = (__int128)t.delay * 1000000000;
    p->low = wall - (after - b->time) - (delay+47999)/48000;
    p->high = wall - (before - b->time) - delay/48000;
    p->launcher = launcher;
    p->root = renderer;
    memcpy(p->data, (uint8_t *)d->data + c->offset, c->size);
    next_tick = p->tick + p->frames;
    tail++;
    started = true;
}
static void process(void *data) {
    (void)data;
    struct pw_buffer *b;
    while ((b = pw_stream_dequeue_buffer(stream))) {
        take(b);
        if (pw_stream_queue_buffer(stream, b) < 0) stop();
    }
    sync_core();
}
static const struct pw_stream_events audio_events = {
    PW_VERSION_STREAM_EVENTS, .process = process, .state_changed = state, .param_changed = params
};
static void done(void *data, uint32_t id, int seq) {
    (void)data;
    if (id != PW_ID_CORE) return;
    if (seq == setup && !stream) {
        if (writers[0] == PW_ID_ANY || sink == PW_ID_ANY) stop();
        char target[32];
        snprintf(target, sizeof(target), "%u", serial);
        stream = pw_stream_new(core, "wb_scene_reader", pw_properties_new(
            PW_KEY_NODE_NAME, "wb_scene_reader", PW_KEY_TARGET_OBJECT, target,
            PW_KEY_MEDIA_CLASS, "Stream/Input/Audio", "stream.capture.sink", "true",
            "node.dont-fallback", "true", "node.dont-move", "true", "node.dont-reconnect", "true", NULL));
        if (!stream) stop();
        pw_stream_add_listener(stream, &stream_hook, &audio_events, NULL);
        uint8_t buf[1024];
        struct spa_pod_builder builder = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
        struct spa_audio_info_raw spec = { .format=SPA_AUDIO_FORMAT_S16_LE, .rate=48000,
            .channels=2, .position={SPA_AUDIO_CHANNEL_FL, SPA_AUDIO_CHANNEL_FR} };
        const struct spa_pod *fmt = spa_format_audio_raw_build(&builder, SPA_PARAM_EnumFormat, &spec);
        if (pw_stream_connect(stream, PW_DIRECTION_INPUT, PW_ID_ANY, PW_STREAM_FLAG_MAP_BUFFERS |
                PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_DONT_RECONNECT, &fmt, 1) < 0) stop();
    } else if (fencing && seq == fence) {
        fencing = false;
        if (!verified()) stop();
        while (head != fenced) {
            struct packet *p = &packets[head % SLOTS];
            size_t size = offsetof(struct packet, data) + p->frames * 4;
            ssize_t sent = send(channel, p, size, MSG_DONTWAIT | MSG_NOSIGNAL);
            // A camera that is behind gets the rest after the next block.
            if (sent < 0 && (errno == EAGAIN || errno == EWOULDBLOCK)) return;
            if (sent != (ssize_t)size) stop();
            head++;
        }
        if (ready >= 0) {
            if (write(ready, "R", 1) != 1) stop();
            close(ready);
            ready = -1;
        }
        sync_core();
    }
}
static void failure(void *d, uint32_t id, int seq, int res, const char *msg) {
    (void)d; (void)id; (void)seq; (void)res; (void)msg; stop();
}
static const struct pw_core_events core_events = { PW_VERSION_CORE_EVENTS, .done=done, .error=failure };
int main(int argc, char **argv) {
    if (argc != 6) stop();
    channel = number(argv[1]); ready = number(argv[2]); renderer = number(argv[3]);
    pulse = number(argv[4]);
    launcher = getppid();
    tag = getenv("WB_SCENE_TAG");
    if (!tag || !*tag) stop();
    pw_init(NULL, NULL);
    struct pw_main_loop *loop = pw_main_loop_new(NULL);
    if (!loop) stop();
    control = pw_main_loop_get_loop(loop);
    watch_pid(renderer);
    watch_pid(pulse);
    watch_pid(launcher);
    if (!pw_loop_add_io(control, channel, SPA_IO_HUP | SPA_IO_ERR, false, lost, NULL)) stop();
    struct pw_context *context = pw_context_new(control, NULL, 0);
    if (!context || !(core = pw_context_connect_fd(context, number(argv[5]), NULL, 0))) stop();
    if (pw_core_add_listener(core, &core_hook, &core_events, NULL) < 0) stop();
    registry = pw_core_get_registry(core, PW_VERSION_REGISTRY, 0);
    if (!registry || pw_registry_add_listener(registry, &registry_hook, &events, NULL) < 0) stop();
    if ((setup = pw_core_sync(core, PW_ID_CORE, 0)) < 0) stop();
    pw_main_loop_run(loop);
    return 1;
}
