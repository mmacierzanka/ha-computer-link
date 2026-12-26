#pragma once

#include <QString>

#include <windows.h>

// The SID of the user of this process, empty when Windows doesn't tell.
QString ownUser();
// The SID of the owner of a pipe, empty when Windows doesn't tell.
QString ownerOf(HANDLE pipe);
