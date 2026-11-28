/* SPDX-License-Identifier: MIT
 * Ordered local output for Shairport Sync 5.6.3. See docs/IPC.md.
 */
#include "audio.h"
#include "common.h"
#include <errno.h>
#include <inttypes.h>
#include <math.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/random.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

enum { PREPARE = 1, START, PCM, FLUSH, STOP, ERROR, VOLUME };
enum { HEADER_SIZE = 64, MAX_PAYLOAD = 65536 };
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static _Thread_local int previous_cancel_state;
static int fd = -1;
static int active = 0;
static uint64_t session, generation, sequence;
static const char *socket_path = "/run/bridge/receiver.sock";
static int32_t attenuation = -1800;
static int muted;

static uint64_t clock_milliseconds(clockid_t clock) {
  struct timespec now;
  if (clock_gettime(clock, &now) != 0) return 0;
  return (uint64_t)now.tv_sec * 1000 + (uint64_t)now.tv_nsec / 1000000;
}

static void enter(void) {
  pthread_setcancelstate(PTHREAD_CANCEL_DISABLE, &previous_cancel_state);
  pthread_mutex_lock(&lock);
}
static void leave(void) {
  pthread_mutex_unlock(&lock);
  pthread_setcancelstate(previous_cancel_state, NULL);
}

static void put16(uint8_t *p, uint16_t n) { p[0] = n >> 8; p[1] = n; }
static void put32(uint8_t *p, uint32_t n) { put16(p, n >> 16); put16(p + 2, n); }
static void put64(uint8_t *p, uint64_t n) { put32(p, n >> 32); put32(p + 4, n); }

/* Caller holds lock. Never waits for HTTP, encoder or socket capacity. Linux
 * accounts approximately twice SO_SNDBUF; requested bound is 64 KiB. A partial
 * record poisons this connection, so a reader can never mistake its tail for a
 * new header. Only a new prepare can reconnect after an error. */
static int record(unsigned type, const void *data, uint32_t length, uint32_t frames,
                  uint32_t timestamp, uint64_t playtime) {
  if (fd < 0) return -1;
  uint8_t header[HEADER_SIZE] = {0};
  memcpy(header, "SASB", 4);
  put16(header + 4, 1); put16(header + 6, type);
  put32(header + 8, length); put32(header + 12, 44100);
  put64(header + 16, session); put64(header + 24, generation);
  put64(header + 32, sequence++); put64(header + 40, timestamp);
  put32(header + 48, frames); put16(header + 52, 2); put16(header + 54, 16);
  put64(header + 56, playtime);
  struct iovec iov[2] = {{header, sizeof(header)}, {(void *)data, length}};
  struct msghdr msg = {.msg_iov = iov, .msg_iovlen = length ? 2 : 1};
  ssize_t n = sendmsg(fd, &msg, MSG_DONTWAIT | MSG_NOSIGNAL);
  if (n != (ssize_t)(sizeof(header) + length)) {
    int send_error = n < 0 ? errno : 0;
    const char *category = n >= 0 ? "partial_write" :
        (send_error == EAGAIN || send_error == EWOULDBLOCK) ? "queue_full" :
        (send_error == EPIPE || send_error == ECONNRESET) ? "peer_closed" : "socket_error";
    warn("bridge: IPC send failed category=%s record_type=%u generation=%" PRIu64
         " sequence=%" PRIu64 " bytes_sent=%zd bytes_expected=%zu errno=%d; session terminated",
         category, type, generation, sequence - 1, n, sizeof(header) + length, send_error);
    close(fd); fd = -1;
    return -1;
  }
  return 0;
}

static int emit_volume(void) {
  uint8_t data[8];
  put32(data, (uint32_t)attenuation); put32(data + 4, muted != 0);
  return record(VOLUME, data, sizeof(data), 0, 0, 0);
}

static int prepare(void) {
  enter();
  if (fd >= 0) close(fd);
  active = 1; fd = -1;
  if (getrandom(&session, sizeof(session), GRND_NONBLOCK) != sizeof(session) || session == 0) {
    leave(); return -1;
  }
  generation = 1; sequence = 0;
  fd = socket(AF_UNIX, SOCK_STREAM | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
  struct sockaddr_un addr = {.sun_family = AF_UNIX};
  memcpy(addr.sun_path, socket_path, strlen(socket_path) + 1);
  int size = 65536;
  if (fd < 0 || setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &size, sizeof(size)) != 0 ||
      connect(fd, (struct sockaddr *)&addr, sizeof(addr)) != 0) {
    int connect_error = errno;
    if (fd >= 0) close(fd);
    fd = -1;
    warn("bridge: receiver IPC unavailable errno=%d; session rejected", connect_error);
    leave(); return -1;
  }
  int result = record(PREPARE, NULL, 0, 0, 0, 0);
  if (!result) result = record(START, NULL, 0, 0, 0, 0);
  if (!result) result = emit_volume();
  leave();
  return result;
}

static int play(void *buf, int frames, int sample_type, uint32_t timestamp, uint64_t playtime) {
  enter();
  int result;
  if (frames <= 0 || frames > MAX_PAYLOAD / 4) {
    const char *reason = "invalid PCM block length";
    record(ERROR, reason, strlen(reason), 0, 0, 0);
    if (fd >= 0) close(fd);
    fd = -1; result = -1;
  } else {
    if (sample_type == play_samples_are_untimed) { timestamp = 0; playtime = 0; }
    result = record(PCM, buf, frames * 4, frames, timestamp, playtime);
  }
  leave();
  return result;
}

static void flush(void) {
  uint64_t began_ms = clock_milliseconds(CLOCK_MONOTONIC);
  uint64_t flushed_generation = 0, submitted_unix_ms = 0;
  int submitted = 0;
  enter();
  uint64_t acquired_ms = clock_milliseconds(CLOCK_MONOTONIC);
  if (fd >= 0) {
    ++generation; sequence = 0;
    flushed_generation = generation;
    submitted = record(FLUSH, NULL, 0, 0, 0, 0) == 0;
    submitted_unix_ms = clock_milliseconds(CLOCK_REALTIME);
    record(START, NULL, 0, 0, 0, 0);
    emit_volume();
  }
  leave();
  /* Measure local submission only, never claim when the speaker became silent.
   * Keep informational logging outside the callback serialization mutex. */
  if (submitted) {
    uint64_t ended_ms = clock_milliseconds(CLOCK_MONOTONIC);
    uint64_t elapsed_ms = began_ms && ended_ms >= began_ms ? ended_ms - began_ms : 0;
    uint64_t lock_wait_ms = began_ms && acquired_ms >= began_ms ? acquired_ms - began_ms : 0;
    inform("bridge receiver: output FLUSH submitted. generation=%" PRIu64
           " unix_ms=%" PRIu64 " callback_elapsed_ms=%" PRIu64 " lock_wait_ms=%" PRIu64,
           flushed_generation, submitted_unix_ms, elapsed_ms, lock_wait_ms);
  }
}

static void stop(void) {
  enter();
  record(STOP, NULL, 0, 0, 0, 0);
  if (fd >= 0) close(fd);
  fd = -1; active = 0;
  leave();
}

static int is_running(void) {
  enter();
  int result = active && fd < 0 ? -1 : 0;
  leave();
  return result;
}

static void volume(double value) {
  enter();
  if (isfinite(value)) {
    attenuation = (int32_t)fmax(-3000, fmin(0, value));
    if (fd >= 0) emit_volume();
  }
  leave();
}

static int mute(int value) {
  enter();
  muted = value != 0;
  if (fd >= 0) emit_volume();
  leave();
  /* player.c in this pinned revision expects 0 for hardware mute success. */
  return 0;
}

static volume_range_t range = {.minimum_volume_dB = -3000, .maximum_volume_dB = 0};
static output_parameters_t output_parameters = {.volume_range = &range};
static output_parameters_t *parameters(void) { return &output_parameters; }

static int init(int argc, char **argv) {
  /* Upstream may pass the original argv when no backend delimiter is present.
   * This backend consumes only validated libconfig settings. */
  (void)argc; (void)argv;
  config.audio_backend_buffer_desired_length = 0.2;
  config.audio_backend_latency_offset = 0;
  parse_audio_options("bridge", 1 << SPS_FORMAT_S16_LE, 1 << SPS_RATE_44100, 1 << 2);
  const char *identity = NULL;
  if (!config.cfg || !config_lookup_string(config.cfg, "bridge.socket_path", &socket_path) ||
      !config_lookup_string(config.cfg, "bridge.identity", &identity))
    die("bridge.socket_path and bridge.identity are required");
  if (strlen(socket_path) >= sizeof(((struct sockaddr_un *)0)->sun_path))
    die("bridge.socket_path is too long");
  if (strlen(identity) != 12 || strspn(identity, "0123456789abcdefABCDEF") != 12)
    die("bridge.identity must be exactly twelve hexadecimal digits");
  memset(config.hw_addr, 0, sizeof(config.hw_addr));
  for (int i = 0; i < 6; ++i) {
    char hex[3] = {identity[i * 2], identity[i * 2 + 1], 0};
    config.hw_addr[i] = (uint8_t)strtoul(hex, NULL, 16);
  }
  return 0;
}

static int32_t get_configuration(unsigned int channels, unsigned int rate, unsigned int format) {
  (void)channels; (void)rate; (void)format;
  return CHANNELS_TO_ENCODED_FORMAT(2) | RATE_TO_ENCODED_FORMAT(44100) |
         FORMAT_TO_ENCODED_FORMAT(SPS_FORMAT_S16_LE);
}

static int configure(int32_t encoded, char **channel_map) {
  if (channel_map) *channel_map = NULL;
  return CHANNELS_FROM_ENCODED_FORMAT(encoded) == 2 && RATE_FROM_ENCODED_FORMAT(encoded) == 44100 &&
         FORMAT_FROM_ENCODED_FORMAT(encoded) == SPS_FORMAT_S16_LE ? 0 : EINVAL;
}

audio_output audio_bridge = {
  .name = "bridge", .init = init, .deinit = stop, .prepare = prepare,
  .get_configuration = get_configuration, .configure = configure,
  .play = play, .stop = stop, .flush = flush, .is_running = is_running,
  .volume = volume, .mute = mute, .parameters = parameters,
  /* No invented physical-speaker delay or clock statistics. */
  .delay = NULL, .stats = NULL
};
