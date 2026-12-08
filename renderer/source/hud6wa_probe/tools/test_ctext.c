/* Host-side wire-byte test for cText(): the 6WA SetText payload must carry
 * one UTF-16BE unit per codepoint (Thai included), never raw UTF-8 bytes.
 * Freestanding on purpose: hud6wa_probe.c declares its own libc prototypes,
 * so this test includes no host headers and prints through the renderer's
 * own log helpers.
 * Build from source/hud6wa_probe:
 *   clang -O1 -o /tmp/test_ctext tools/test_ctext.c && /tmp/test_ctext
 */
#define main renderer_main
#include "../hud6wa_probe.c"
#undef main

static int fails;

static void report(const char *name, const Call *c, const unsigned char *want, u32 wn) {
    int ok = c->n == wn;
    for (u32 i = 0; ok && i < wn; i++) ok = c->p[i] == want[i];
    Line l; l.n = 0;
    if (ok) { ls(&l, "ok   "); ls(&l, name); lend(&l); return; }
    ls(&l, "FAIL "); ls(&l, name); ls(&l, ": got");
    for (u32 i = 0; i < c->n; i++) { ls(&l, " "); lh(&l, c->p[i], 2); }
    ls(&l, " want");
    for (u32 i = 0; i < wn; i++) { ls(&l, " "); lh(&l, want[i], 2); }
    lend(&l);
    fails++;
}

int main(void) {
    /* frame: handle BE, flag 00, units..., 00 00 */
    Call a = cText(4, "Soi 24");
    static const unsigned char wa[] = {0x00,0x04,0x00, 0x00,'S',0x00,'o',0x00,'i',0x00,' ',0x00,'2',0x00,'4', 0x00,0x00};
    report("ascii unchanged", &a, wa, sizeof wa);

    Call t = cText(4, "\xE0\xB8\x81\xE0\xB8\x82\xE0\xB8\x99");   /* ก ข น */
    static const unsigned char wt[] = {0x00,0x04,0x00, 0x0E,0x01, 0x0E,0x02, 0x0E,0x19, 0x00,0x00};
    report("thai base chars", &t, wt, sizeof wt);

    Call m = cText(4, "\xE0\xB8\x81\xE0\xB8\xB1\xE0\xB9\x88");    /* ก + ั + ่ combining marks */
    static const unsigned char wm[] = {0x00,0x04,0x00, 0x0E,0x01, 0x0E,0x31, 0x0E,0x48, 0x00,0x00};
    report("thai combining marks", &m, wm, sizeof wm);

    Call e = cText(4, "x\xF0\x9F\x98\x80y");                      /* emoji: no surrogates on the 6WA */
    static const unsigned char we[] = {0x00,0x04,0x00, 0x00,'x', 0x00,0x20, 0x00,'y', 0x00,0x00};
    report("astral becomes space", &e, we, sizeof we);

    char big[3 * 32 + 1];
    for (int i = 0; i < 32; i++) { big[3 * i] = (char)0xE0; big[3 * i + 1] = (char)0xB8; big[3 * i + 2] = (char)0x81; }
    big[sizeof big - 1] = 0;
    Call b = cText(4, big);
    Line l; l.n = 0;
    if (b.n == 3 + 64 + 2) { ls(&l, "ok   32 thai units fit the 69-byte frame"); }
    else { ls(&l, "FAIL 32-unit frame n="); ld(&l, b.n); fails++; }
    lend(&l);

    l.n = 0;
    if (fails) { ls(&l, "FAILURES: "); ld(&l, (u32)fails); } else { ls(&l, "ALL OK"); }
    lend(&l);
    return fails != 0;
}
