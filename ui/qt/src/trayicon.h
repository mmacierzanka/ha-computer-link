#pragma once

#include <QIcon>
#include <QObject>

#include <memory>

class QMenu;

// The icon in the panel. Implemented by each platform.
class TrayIcon : public QObject
{
    Q_OBJECT

public:
    // The icon while nothing is counted down. `connected` tells whether the service is running.
    static QIcon stateIcon(bool connected);

    // The menu must have all its actions already and outlive the icon.
    TrayIcon(QMenu *menu, QObject *parent);
    ~TrayIcon() override;

    void setIcon(const QIcon &icon);
    void setToolTip(const QString &text);
    // Whether the user should see the icon now. Without effect where the panel doesn't ask for it.
    void setRelevant(bool relevant);
    void show();

Q_SIGNALS:
    void activated();
    void menuAboutToShow();

private:
    struct Private;
    const std::unique_ptr<Private> d;
};
