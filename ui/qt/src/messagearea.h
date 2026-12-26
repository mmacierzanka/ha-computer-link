#pragma once

#include <QWidget>

class QLabel;

// Plain text that wraps and can be selected.
QLabel *createValueLabel();

// Lets a screen reader read `text`, which `source` shows.
void announce(QWidget *source, const QString &text);

// An icon with a text next to it.
class MessageArea : public QWidget
{
public:
    enum Kind { Information, Warning };

    explicit MessageArea(QWidget *parent = nullptr);

    QString text() const;
    // Shows the text and announces it.
    void showMessage(Kind kind, const QString &text);
    void clear();

private:
    QLabel *m_icon;
    QLabel *m_text;
};
