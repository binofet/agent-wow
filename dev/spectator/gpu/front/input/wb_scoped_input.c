/* Private Wine fixture input for the copied WoW login and selection UI. */
#define WIN32_LEAN_AND_MEAN
#define _WIN32_WINNT 0x0600
#include <windows.h>

#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <wchar.h>

#define SECRET_LENGTH 16u
#define MESSAGE_TIMEOUT_MS 1500u

struct target {
    HANDLE process;
    const wchar_t *image;
    DWORD pid;
    HWND window;
    DWORD thread;
    RECT client;
    unsigned delivered;
};

struct window_search {
    const wchar_t *image;
    DWORD pid;
    HWND window;
    unsigned count;
};

static int parse_id(const wchar_t *text, int base, DWORD *value)
{
    wchar_t *end = NULL;
    if (text[0] < L'0' || text[0] > L'9')
        return 0;
    errno = 0;
    unsigned long id = wcstoul(text, &end, base);
    if (errno || end == text || *end || !id)
        return 0;
    *value = (DWORD)id;
    return 1;
}

static int same_text(const wchar_t *a, const wchar_t *b)
{
    return CompareStringOrdinal(a, -1, b, -1, TRUE) == CSTR_EQUAL;
}

static int exact_image(HANDLE process, const wchar_t *expected)
{
    wchar_t wanted[32768];
    wchar_t actual[32768];
    DWORD capacity = (DWORD)(sizeof(actual) / sizeof(actual[0]));
    DWORD length;
    const wchar_t *basename;

    if (!expected[0] || expected[1] != L':' || expected[2] != L'\\')
        return 0;
    length = GetFullPathNameW(expected, (DWORD)(sizeof(wanted) / sizeof(wanted[0])), wanted, NULL);
    if (!length || length >= sizeof(wanted) / sizeof(wanted[0]))
        return 0;
    basename = wcsrchr(wanted, L'\\');
    return basename && same_text(basename + 1, L"Wow.exe") &&
           QueryFullProcessImageNameW(process, 0, actual, &capacity) && same_text(wanted, actual);
}

static int is_game_window(HWND window, DWORD expected_pid, DWORD *thread, RECT *rect)
{
    wchar_t title[80];
    DWORD owner = 0;
    DWORD candidate_thread = GetWindowThreadProcessId(window, &owner);
    if (!candidate_thread || owner != expected_pid || GetAncestor(window, GA_ROOT) != window)
        return 0;
    if (!GetWindowTextW(window, title, (int)(sizeof(title) / sizeof(title[0]))) ||
        wcscmp(title, L"World of Warcraft") != 0 || !GetClientRect(window, rect))
        return 0;
    if (rect->left != 0 || rect->top != 0 || rect->right <= 0 || rect->bottom <= 0 ||
        rect->right > INT16_MAX || rect->bottom > INT16_MAX)
        return 0;
    *thread = candidate_thread;
    return 1;
}

static BOOL CALLBACK find_window(HWND window, LPARAM argument)
{
    struct window_search *search = (struct window_search *)(uintptr_t)argument;
    DWORD pid = 0;
    DWORD thread;
    RECT rect;
    HANDLE process;

    if (!GetWindowThreadProcessId(window, &pid) || !is_game_window(window, pid, &thread, &rect))
        return TRUE;
    process = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION | SYNCHRONIZE, FALSE, pid);
    if (!process)
        return TRUE;
    if (exact_image(process, search->image) && WaitForSingleObject(process, 0) == WAIT_TIMEOUT) {
        search->pid = pid;
        search->window = window;
        search->count++;
    }
    CloseHandle(process);
    return TRUE;
}

static int setup_target(struct target *target, const wchar_t *image, HWND expected_window)
{
    target->image = image;
    target->process = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION | SYNCHRONIZE, FALSE, target->pid);
    if (!target->process || !exact_image(target->process, target->image) ||
        WaitForSingleObject(target->process, 0) != WAIT_TIMEOUT)
        return 0;
    target->window = expected_window;
    return is_game_window(target->window, target->pid, &target->thread, &target->client);
}

static int send_to_game(struct target *target, UINT message, WPARAM wparam, LPARAM lparam)
{
    RECT rect;
    DWORD thread;
    DWORD_PTR result = 0;
    if (WaitForSingleObject(target->process, 0) != WAIT_TIMEOUT || !exact_image(target->process, target->image) ||
        !is_game_window(target->window, target->pid, &thread, &rect) ||
        thread != target->thread || !EqualRect(&rect, &target->client)) {
        fprintf(stderr, "private input target image, identity, or client rectangle changed\n");
        return 0;
    }
    SetLastError(ERROR_SUCCESS);
    if (!SendMessageTimeoutW(target->window, message, wparam, lparam,
                             SMTO_BLOCK | SMTO_ABORTIFHUNG | SMTO_ERRORONEXIT,
                             MESSAGE_TIMEOUT_MS, &result)) {
        fprintf(stderr, "private UI message 0x%x failed, Win32 error %lu\n",
                message, (unsigned long)GetLastError());
        return 0;
    }
    target->delivered++;
    return 1;
}

static int type_text(struct target *target, const char *text, size_t length)
{
    for (size_t i = 0; i < length; i++) {
        if (!send_to_game(target, WM_CHAR, (WPARAM)(unsigned char)text[i], 1))
            return 0;
    }
    return 1;
}

static int press_key(struct target *target, UINT key)
{
    if (key != VK_TAB && key != VK_RETURN)
        return 0;
    const DWORD scan = MapVirtualKeyW(key, MAPVK_VK_TO_VSC);
    const DWORD down = 1u | ((scan & 0xffu) << 16);
    const DWORD up = down | 0xc0000000u;
    return send_to_game(target, WM_KEYDOWN, key, (LPARAM)down) &&
           send_to_game(target, WM_KEYUP, key, (LPARAM)up);
}

static int read_synthetic_secret(char secret[SECRET_LENGTH + 2u])
{
    HANDLE input = GetStdHandle(STD_INPUT_HANDLE);
    DWORD kind;
    size_t used = 0;
    if (!input || input == INVALID_HANDLE_VALUE)
        return 0;
    kind = GetFileType(input);
    if (kind != FILE_TYPE_PIPE && kind != FILE_TYPE_DISK)
        return 0;
    for (;;) {
        DWORD n = 0;
        if (used == SECRET_LENGTH + 2u) {
            char surplus = 0;
            if (!ReadFile(input, &surplus, 1, &n, NULL) && GetLastError() != ERROR_BROKEN_PIPE)
                return 0;
            SecureZeroMemory(&surplus, 1);
            if (n)
                return 0;
            break;
        }
        if (!ReadFile(input, secret + used, (DWORD)(SECRET_LENGTH + 2u - used), &n, NULL)) {
            if (GetLastError() != ERROR_BROKEN_PIPE)
                return 0;
            break;
        }
        if (!n)
            break;
        used += n;
    }
    if (used && secret[used - 1] == '\n')
        used--;
    if (used && secret[used - 1] == '\r')
        used--;
    if (used != SECRET_LENGTH)
        return 0;
    for (size_t i = 0; i < used; i++) {
        const char ch = secret[i];
        if (!((ch >= '0' && ch <= '9') || (ch >= 'A' && ch <= 'F')))
            return 0;
    }
    return 1;
}

static void receipt(const struct target *target, const char *phase, const char *action)
{
    printf("{\"phase\":\"%s\",\"action\":\"%s\",\"win32Pid\":%lu,\"hwnd\":\"0x%lx\","
           "\"width\":%ld,\"height\":%ld,\"messagesDelivered\":%u}\n",
           phase, action, (unsigned long)target->pid, (unsigned long)(uintptr_t)target->window,
           (long)target->client.right, (long)target->client.bottom, target->delivered);
    fflush(stdout);
}

int wmain(int argc, wchar_t **argv)
{
    struct target target = {0};
    DWORD window_id = 0;
    HWND expected_window = NULL;
    char secret[SECRET_LENGTH + 2u] = {0};
    int login, delivered;
    const int inspect = argc == 3 && wcscmp(argv[1], L"inspect") == 0;
    const wchar_t *image;
    const char *action;
    int status = 1;

    if (inspect) {
        struct window_search search = {argv[2], 0, NULL, 0};
        if (!EnumWindows(find_window, (LPARAM)(uintptr_t)&search) || search.count != 1) {
            fprintf(stderr, "expected one private game window with the exact supplied Wow.exe image path\n");
            return 1;
        }
        target.pid = search.pid;
        expected_window = search.window;
        image = argv[2];
        login = 0;
        action = "inspect";
    } else {
        if (argc != 5 || (wcscmp(argv[1], L"login") && wcscmp(argv[1], L"enter-world")) ||
            !parse_id(argv[2], 10, &target.pid) || !parse_id(argv[4], 0, &window_id)) {
            fprintf(stderr, "usage: wb-scoped-input.exe inspect ABSOLUTE_COPIED_WOW_EXE\n"
                    "       wb-scoped-input.exe login|enter-world WIN32_PID ABSOLUTE_COPIED_WOW_EXE HWND\n");
            return 2;
        }
        expected_window = (HWND)(uintptr_t)window_id;
        image = argv[3];
        login = wcscmp(argv[1], L"login") == 0;
        action = login ? "login" : "enter-world";
    }
    if (!setup_target(&target, image, expected_window)) {
        fprintf(stderr, "expected live copied Wow.exe with the exact bound PID, image and window\n");
        goto done;
    }
    receipt(&target, "target_verified", action);
    if (inspect) {
        status = 0;
        goto done;
    }
    if (login) {
        if (!read_synthetic_secret(secret)) {
            fprintf(stderr, "login requires the 16-hex one-run OBSERVER secret on closed file or pipe stdin\n");
            goto done;
        }
        /* This helper is for a fresh blank copied login profile: account
         * field starts focused. Use native Tab/Enter navigation, without
         * assuming a posted mouse position changes the client cursor. */
        delivered = type_text(&target, "OBSERVER", 8) && press_key(&target, VK_TAB) &&
                    type_text(&target, secret, SECRET_LENGTH) && press_key(&target, VK_RETURN);
    } else {
        delivered = press_key(&target, VK_RETURN);
    }
    receipt(&target, delivered ? "messages_delivered" : "delivery_incomplete", action);
    status = delivered ? 0 : 1;
done:
    SecureZeroMemory(secret, sizeof(secret));
    if (target.process)
        CloseHandle(target.process);
    return status;
}
