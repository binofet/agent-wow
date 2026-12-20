#pragma once

#include <cstdint>
#include <cstdio>

namespace wb_capture {

// Only durations cross the Wine boundary. QPC and the native steady clock
// need not have the same epoch. -1 denotes an unavailable observation.
struct PresentTiming {
    long long interval=-1,game=-1,native=-1,lock=-1,pace=-1,flush=-1,queue=-1;

    int format(char* out, std::size_t capacity) const {
        return std::snprintf(out,capacity,":%lld:%lld:%lld:%lld:%lld:%lld:%lld",
                             interval,game,native,lock,pace,flush,queue);
    }
    bool parse(const char* in) {
        int end=0;
        return std::sscanf(in,":%lld:%lld:%lld:%lld:%lld:%lld:%lld%n",
                           &interval,&game,&native,&lock,&pace,&flush,&queue,&end)==7 && !in[end];
    }
};

inline long long elapsed_us(std::int64_t start,std::int64_t end,std::int64_t frequency) {
    if(start<0 || end<start || frequency<=0)return -1;
    const auto ticks=end-start;
    return (ticks/frequency)*1'000'000+(ticks%frequency)*1'000'000/frequency;
}

// The native Present is forwarded after the marker. Charge its duration
// to the next interval only for adjacent calls on this presenting thread.
struct PreviousPresent {
    std::uint64_t sequence=0;
    std::int64_t entry=-1,forward=-1,returned=-1;

    PresentTiming next(std::uint64_t current,std::int64_t now,std::int64_t frequency) const {
        PresentTiming timing;
        if(sequence && sequence+1==current) {
            timing.interval=elapsed_us(entry,now,frequency);
            timing.game=elapsed_us(returned,now,frequency);
            timing.native=elapsed_us(forward,returned,frequency);
        }
        return timing;
    }
};
} // namespace wb_capture
