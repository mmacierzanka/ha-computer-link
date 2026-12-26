#pragma once

#include <QObject>
#include <QStringList>
#include <QUrl>

#include <memory>

// A notification on the desktop. Its texts are plain text. It deletes itself once it is closed, and disappears from the
// screen together with its parent. Implemented by each platform.
class DesktopNotification : public QObject
{
    Q_OBJECT

public:
    // The user can set up each kind separately in the notification settings of the desktop.
    enum class Kind { ShutdownScheduled, CancelFailed, RestartFailed, FromHomeAssistant, ScreenUnlocked, AnswerFailed };
    // A critical one stays on the screen until it is closed.
    enum class Urgency { Low, Normal, Critical };

    // To be called once at the start of the only instance. Where the desktop keeps the notifications of a program that has
    // ended, this removes the old ones now and the new ones when the application quits.
    static void prepare();
    // Whether update() changes the text without disturbing the user.
    static bool updatesQuietly();

    DesktopNotification(Kind kind, const QString &title, const QString &text, QObject *parent = nullptr);
    ~DesktopNotification() override;

    // These only before show().
    void setUrgency(Urgency urgency);
    // What a click on the notification itself does.
    void setClickLabel(const QString &label);
    void setButtons(const QStringList &labels);

    void show();
    void update(const QString &text);
    void close();
    // Opens a page after a click on this notification.
    void openUrl(const QUrl &url) const;

Q_SIGNALS:
    void clicked();
    void buttonClicked(int index);
    // Doesn't have to follow a close() that came before the notification was sent.
    void closed();

private:
    struct Private;
    const std::unique_ptr<Private> d;
};
