#pragma once

#include <QObject>

#include <memory>

// Lets only one instance run, and lets a second launch bring up the window of the running one. Implemented by each
// platform.
class SingleInstance : public QObject
{
    Q_OBJECT

public:
    // What the launch gave this program to bring a window to the front, empty when the platform doesn't need it. To be
    // read before QApplication, which takes it away.
    static QString launchToken();
    // For a launch that turned out to open no window: a window opened later would use the token in vain.
    static void discardLaunchToken();

    explicit SingleInstance(const QString &token);
    ~SingleInstance() override;

    // Whether this is the only instance now. Otherwise asks the running one to show its window, if `activate` is set.
    bool acquire(bool activate);
    // Lets a launch at this very moment take over.
    void release();

Q_SIGNALS:
    // A second launch asks for the window.
    void activated();

private:
    struct Private;
    const std::unique_ptr<Private> d;
};
