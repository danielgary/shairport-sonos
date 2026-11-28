/* SPDX-License-Identifier: MIT
 * Compile with the actual pinned upstream headers, not a duplicate backend API.
 */
#include "audio_bridge.c"
#include "player.h"
#include <assert.h>
#include <stdarg.h>

shairport_cfg config;
static char last_warning[512];
static unsigned warning_count;
static char last_information[512];
void parse_audio_options(const char *s, uint32_t f, uint32_t r, uint32_t c) {
  (void)s; (void)f; (void)r; (void)c;
}
void _warn(const char *file, const int line, const char *format, ...) {
  (void)file; (void)line;
  va_list args; va_start(args, format);
  vsnprintf(last_warning, sizeof(last_warning), format, args);
  va_end(args); ++warning_count;
}
void _debug(const char *file, const int line, int level, const char *format, ...) {
  (void)file; (void)line; (void)level; (void)format;
}
void _inform(const char *file, const int line, const char *format, ...) {
  (void)file; (void)line;
  va_list args; va_start(args, format);
  vsnprintf(last_information, sizeof(last_information), format, args);
  va_end(args);
}
unsigned int sps_format_sample_size(sps_format_t format) {
  assert(format == SPS_FORMAT_S16_LE); return 2;
}
void malloc_cleanup(void *arg) { free(*(void **)arg); }
int64_t generate_zero_frames(char *out, size_t frames, int dither, int64_t random,
                             uint32_t encoded) {
  (void)dither; (void)encoded; memset(out, 0, frames * 4); return random;
}
static void actual_upstream_priming(rtsp_conn_info *conn, int64_t frame_gap) {
  void *silence;
#include "bridge_priming_test.inc"
}
static size_t priming_frames;
static int priming_play(void *buf, int frames, int sample_type, uint32_t timestamp, uint64_t playtime) {
  (void)buf; (void)timestamp; (void)playtime;
  assert(sample_type == play_samples_are_untimed);
  priming_frames += frames; return 0;
}
void _die(const char *file, const int line, const char *format, ...) {
  (void)file; (void)line; (void)format; abort();
}
static uint64_t get64(const uint8_t *p) {
  uint64_t n = 0;
  for (int i = 0; i < 8; ++i) n = (n << 8) | p[i];
  return n;
}
static unsigned get32(const uint8_t *p) {
  return (unsigned)p[0] << 24 | (unsigned)p[1] << 16 | (unsigned)p[2] << 8 | p[3];
}
static void exact(int s, void *buffer, size_t length) {
  size_t n = 0;
  while (n < length) {
    ssize_t k = read(s, (char *)buffer + n, length - n);
    assert(k > 0); n += k;
  }
}
static void next(int s, unsigned type, uint64_t gen, uint64_t seq) {
  uint8_t h[64], payload[MAX_PAYLOAD];
  exact(s, h, sizeof(h));
  assert(memcmp(h, "SASB", 4) == 0 && h[5] == 1);
  assert(h[7] == type && get64(h + 24) == gen && get64(h + 32) == seq);
  unsigned n = get32(h + 8);
  assert(n <= sizeof(payload));
  if (n) exact(s, payload, n);
  if (type == PCM) assert(n == get32(h + 48) * 4);
}
static void pair(int *reader) {
  int sv[2]; assert(socketpair(AF_UNIX, SOCK_STREAM, 0, sv) == 0);
  fd = sv[0]; *reader = sv[1]; session = 42; generation = 1; sequence = 0; active = 1;
}
static void *writer(void *unused) {
  (void)unused;
  int16_t pcm[2] = {123, -123};
  for (int i = 0; i < 20; ++i) assert(play(pcm, 1, 1, i, 12345) == 0);
  return NULL;
}
static void *resetter(void *unused) {
  (void)unused;
  for (int i = 0; i < 10; ++i) flush();
  return NULL;
}
int main(void) {
  char path[100], configuration[512];
  snprintf(path, sizeof(path), "/tmp/bridge-adapter-%ld.sock", (long)getpid());
  snprintf(configuration, sizeof(configuration),
           "bridge={socket_path=\"%s\";identity=\"02aabbccddee\";};", path);
  config_t cfg; config_init(&cfg); assert(config_read_string(&cfg, configuration));
  config.cfg = &cfg; assert(init(0, NULL) == 0);
  assert(config.hw_addr[0] == 2 && config.hw_addr[5] == 0xee && config.hw_addr[6] == 0);
  int listener = socket(AF_UNIX, SOCK_STREAM, 0); assert(listener >= 0);
  struct sockaddr_un address = {.sun_family = AF_UNIX}; strcpy(address.sun_path, path);
  assert(bind(listener, (struct sockaddr *)&address, sizeof(address)) == 0);
  assert(listen(listener, 1) == 0); assert(prepare() == 0);
  int peer = accept(listener, NULL, NULL); assert(peer >= 0);
  next(peer, PREPARE, 1, 0); next(peer, START, 1, 1); next(peer, VOLUME, 1, 2);
  stop(); next(peer, STOP, 1, 3); close(peer); close(listener); unlink(path);
  config_destroy(&cfg); config.cfg = NULL;

  int reader;
  /* The actual pinned player branch must skip ONLY bridge hardware priming.
   * Another no-delay backend still gets the upstream lead-in behavior. */
  rtsp_conn_info *connection = calloc(1, sizeof(*connection)); assert(connection);
  audio_output simulated_output = {.name = "bridge", .play = priming_play};
  config.output = &simulated_output;
  config.current_output_configuration = get_configuration(2, 44100, SPS_FORMAT_S16_LE);
  connection->ab_buffering = 1;
  actual_upstream_priming(connection, 88200);
  assert(priming_frames == 0 && connection->ab_buffering == 0);
  simulated_output.name = "synthetic-other-backend";
  actual_upstream_priming(connection, 88200);
  assert(priming_frames == 88200);
  free(connection); config.output = NULL;

  pair(&reader);
  int16_t pcm[4] = {1, 2, 3, 4};
  assert(play(pcm, 2, 1, 99, 12345) == 0);
  next(reader, PCM, 1, 0);
  flush(); next(reader, FLUSH, 2, 0); next(reader, START, 2, 1); next(reader, VOLUME, 2, 2);
  assert(strstr(last_information, "output FLUSH submitted. generation=2 unix_ms="));
  assert(strstr(last_information, " callback_elapsed_ms="));
  assert(strstr(last_information, " lock_wait_ms="));
  assert(play(pcm, 2, 0, 99, 12345) == 0); next(reader, PCM, 2, 3);
  stop(); next(reader, STOP, 2, 4);
  uint8_t byte; assert(read(reader, &byte, 1) == 0); close(reader);
  assert(is_running() == 0);

  /* Actual source silence and untimed loss concealment are still PCM records. */
  pair(&reader);
  int16_t silence[4] = {0};
  assert(play(silence, 2, play_samples_are_timed, 99, 12345) == 0);
  next(reader, PCM, 1, 0);
  assert(play(silence, 2, play_samples_are_untimed, 0, 0) == 0);
  next(reader, PCM, 1, 1);
  stop(); close(reader);

  pair(&reader);
  pthread_t a, b; assert(pthread_create(&a, NULL, writer, NULL) == 0);
  assert(pthread_create(&b, NULL, resetter, NULL) == 0);
  pthread_join(a, NULL); pthread_join(b, NULL);
  uint64_t gen = 1, seq = 0;
  for (int i = 0; i < 50; ++i) {
    uint8_t h[64], data[8]; exact(reader, h, 64);
    if (h[7] == FLUSH) { ++gen; seq = 0; }
    assert(get64(h + 24) == gen && get64(h + 32) == seq++);
    unsigned n = get32(h + 8); assert(n <= 8);
    if (n) exact(reader, data, n);
  }
  stop(); close(reader);

  pair(&reader);
  int size = 1024; assert(setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &size, sizeof(size)) == 0);
  char big[MAX_PAYLOAD] = {0};
  assert(play(big, MAX_PAYLOAD / 4, 1, 0, 0) == -1);
  assert(fd == -1 && is_running() == -1);
  assert(strstr(last_warning, "category=partial_write"));
  assert(strstr(last_warning, "record_type=3 generation=1 sequence=0"));
  assert(strstr(last_warning, "bytes_expected=65600 errno=0"));
  unsigned warnings = warning_count;
  assert(play(pcm, 2, 1, 0, 0) == -1);
  assert(warning_count == warnings); /* A poisoned session logs once, not per PCM. */
  stop(); close(reader);

  pair(&reader);
  assert(setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &size, sizeof(size)) == 0);
  while (send(fd, big, sizeof(big), MSG_DONTWAIT | MSG_NOSIGNAL) > 0) {}
  assert(errno == EAGAIN || errno == EWOULDBLOCK);
  assert(play(pcm, 2, 1, 0, 0) == -1);
  assert(strstr(last_warning, "category=queue_full"));
  stop(); close(reader);

  pair(&reader); close(reader);
  assert(play(pcm, 2, 1, 0, 0) == -1); assert(fd == -1);
  assert(strstr(last_warning, "category=peer_closed"));
  stop();

  assert(configure(get_configuration(8, 48000, SPS_FORMAT_S32_LE), NULL) == 0);
  assert(configure(CHANNELS_TO_ENCODED_FORMAT(1), NULL) == EINVAL);
  puts("backend ordering, priming suppression, source silence preservation and categorized IPC failure tests passed");
  return 0;
}
