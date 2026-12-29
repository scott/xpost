// Command xpost-fakelinkedin runs the local fake LinkedIn provider
// (package lifake: OAuth, OpenID userinfo, image and document upload, and
// create-post) for demos and screenshots. It never contacts LinkedIn.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/scott/xpost/internal/liauth/lifake"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8102", "listen address (loopback only)")
	clientID := flag.String("client-id", "example-li-client-id", "client id the fake expects")
	flag.Parse()
	if !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") && *addr != "127.0.0.1" {
		log.Fatal("xpost-fakelinkedin: listen on loopback only")
	}
	f := &lifake.Server{
		ClientID:     *clientID,
		ClientSecret: os.Getenv("XPOST_LI_CLIENT_SECRET"),
		Members: map[string]lifake.Member{
			"alex": {Sub: "demoAlexSub", Name: "Alex Rivera", Picture: "https://example.com/alex.png"},
		},
	}
	base := "http://" + *addr
	fmt.Printf("fake LinkedIn on %s. For xpost serve, set:\n  XPOST_LINKEDIN_ENABLED=1\n  XPOST_LI_CLIENT_ID=%s\n  XPOST_LI_AUTHORIZE_URL=%s/oauth/v2/authorization\n  XPOST_LI_TOKEN_URL=%s/oauth/v2/accessToken\n  XPOST_LI_USERINFO_URL=%s/v2/userinfo\n  XPOST_LI_API_URL=%s\n"+
		"Created posts: GET %s/_fake/posts. Sign-in member: alex (Alex Rivera).\n",
		base, *clientID, base, base, base, base, base)
	log.Fatal(http.ListenAndServe(*addr, f.Handler()))
}
