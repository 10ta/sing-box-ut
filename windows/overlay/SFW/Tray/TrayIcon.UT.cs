using System.Runtime.InteropServices;
using Microsoft.UI.Dispatching;

namespace SFW.Tray;

// A double click on the tray icon opens the window and nothing else. Upstream
// shows the menu on the first click: the menu takes the focus, which closes the
// taskbar's overflow area under the second click, and the window then opens
// without the right to come to the front. Here a left click waits for a second
// one before it shows the menu. The right button and the keyboard do not wait.
internal sealed unsafe partial class TrayIcon
{
    // Most double clicks are faster. A slower one still opens the window, after a glimpse of the menu.
    private const uint MenuDelayUT = 300;
    // Releasing the button of a double click counts as a click too, however long opening the window takes.
    private const long ReleaseLimitUT = 2000;

    private DispatcherQueueTimer? _menuTimerUT;
    private long? _clickedAtUT;
    private long? _releaseFromUT;

    // Runs as the message arrives: posted work can wait behind a busy window.
    private void PostClickUT()
    {
        var now = Environment.TickCount64;
        var release = _releaseFromUT;
        _releaseFromUT = null;
        if (now - release < ReleaseLimitUT) return;
        if (now - _clickedAtUT < GetDoubleClickTime())
        {
            // Two clicks that the taskbar did not report as a double click.
            CancelClickUT();
            _queue.TryPost(OpenWindow);
            return;
        }
        _clickedAtUT = now;
        _queue.TryPost(() => ClickUT(now));
    }

    private void NoteDoubleClickUT()
    {
        CancelClickUT();
        _releaseFromUT = Environment.TickCount64;
    }

    private void CancelClickUT()
    {
        _menuTimerUT?.Stop();
        _clickedAtUT = null;
    }

    private void ClickUT(long clickedAt)
    {
        // A second click came meanwhile.
        if (_clickedAtUT != clickedAt) return;
        if (!_self.IsAllocated || !IsVisible) return;
        if (_menu?.IsOpen == true)
        {
            _menu.Hide();
            return;
        }
        // Pressing the button has just closed the menu.
        var limit = GetDoubleClickTime();
        if (_menu != null && clickedAt - _menu.HiddenAt < limit) return;
        if (_menuTimerUT == null)
        {
            _menuTimerUT = _queue.CreateTimer();
            _menuTimerUT.IsRepeating = false;
            _menuTimerUT.Tick += (_, _) =>
            {
                AllowForegroundUT();
                ToggleMenu();
            };
        }
        _menuTimerUT.Interval = TimeSpan.FromMilliseconds(Math.Min(limit, MenuDelayUT));
        _menuTimerUT.Start();
    }

    // Windows lets only the process with the latest input take the foreground, and
    // the click went to the taskbar. An empty mouse event makes that this process.
    private static void AllowForegroundUT()
    {
        var input = new InputUT();
        SendInput(1, &input, sizeof(InputUT));
    }

    private void BringToFrontUT()
    {
        const int swRestore = 9;
        if (IsIconic(_window) != 0) ShowWindow(_window, swRestore);
        SetForegroundWindow(_window);
    }

    // INPUT with its largest member, MOUSEINPUT; all zero is a mouse event that does nothing.
    [StructLayout(LayoutKind.Sequential)]
    private struct InputUT
    {
        public uint Type;
        public MouseInputUT Mouse;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct MouseInputUT
    {
        public int X, Y;
        public uint Data, Flags, Time;
        public nuint ExtraInfo;
    }

    [LibraryImport("user32.dll")]
    private static partial uint SendInput(uint count, InputUT* inputs, int size);
    [LibraryImport("user32.dll")]
    private static partial int IsIconic(nint window);
    [LibraryImport("user32.dll")]
    private static partial int ShowWindow(nint window, int command);
    [LibraryImport("user32.dll")]
    private static partial int SetForegroundWindow(nint window);
}
